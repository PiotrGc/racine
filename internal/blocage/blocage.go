// Package blocage dit si un nom est dans la liste des domaines refusés. Bloquer pub.test bloque aussi a.pub.test, mais
// pas monpub.test. Une liste d'exceptions, écrite à la main, passe avant. Utilisé par service.go.
//
// Une vraie liste compte des centaines de milliers de domaines. Les garder en texte prendrait des dizaines de Mo ; ici,
// chaque domaine devient une empreinte de 64 bits, dans un tableau trié : 8 octets par domaine, et une recherche par
// dichotomie. Deux domaines peuvent avoir la même empreinte, mais avec un million de domaines, le risque est d'environ
// une chance sur dix mille milliards par recherche. La graine change à chaque chargement : personne ne peut fabriquer
// un nom qui tombe exprès sur une empreinte de la liste.
package blocage

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/PiotrGc/racine/internal/message"
)

// Une liste plus grosse que ça est abîmée ou piégée.
const (
	maxOctets   = 64 << 20
	maxDomaines = 5_000_000
)

// ensemble : les empreintes triées d'une liste de domaines.
type ensemble struct {
	graine     maphash.Seed
	empreintes []uint64
}

func (e *ensemble) contient(cle message.Nom) bool {
	_, trouve := slices.BinarySearch(e.empreintes, maphash.String(e.graine, string(cle)))
	return trouve
}

// contenu est ce que les questions lisent. Jamais modifié : un rechargement en fabrique un neuf et le remplace d'un coup.
type contenu struct {
	refuses, exceptions *ensemble
}

// Liste est la liste en service. Sûre entre plusieurs goroutines.
type Liste struct {
	cheminRefuses, cheminExceptions string
	actuel                          atomic.Pointer[contenu]
}

// Charger lit les deux fichiers. Un chemin d'exceptions vide : pas d'exceptions.
func Charger(refuses, exceptions string) (*Liste, error) {
	l := &Liste{cheminRefuses: refuses, cheminExceptions: exceptions}
	return l, l.Recharger()
}

// Recharger relit les fichiers. Si l'un est refusé, l'ancienne liste reste en service.
func (l *Liste) Recharger() error {
	refuses, err := lireFichier(l.cheminRefuses)
	if err != nil {
		return err
	}
	if len(refuses.empreintes) == 0 {
		return fmt.Errorf("%s : aucun domaine", l.cheminRefuses)
	}
	exceptions := &ensemble{graine: maphash.MakeSeed()}
	if l.cheminExceptions != "" {
		if exceptions, err = lireFichier(l.cheminExceptions); err != nil {
			return err
		}
	}
	l.actuel.Store(&contenu{refuses, exceptions})
	return nil
}

// Bloque dit si ce nom, ou un domaine au-dessus, est refusé, sans exception.
func (l *Liste) Bloque(n message.Nom) bool {
	c := l.actuel.Load()
	return dedans(c.refuses, n) && !dedans(c.exceptions, n)
}

// Autorise dit si une exception couvre ce nom.
func (l *Liste) Autorise(n message.Nom) bool { return dedans(l.actuel.Load().exceptions, n) }

// dedans cherche le nom, puis son parent, jusqu'au domaine de premier niveau. L'étiquette est l'unité : monpub.test ne
// ressemble jamais à pub.test.
func dedans(e *ensemble, n message.Nom) bool {
	for n = n.Cle(); n != message.Racine; n = n.Parent() {
		if e.contient(n) {
			return true
		}
	}
	return false
}

// Taille rend le nombre de domaines refusés, pour /metrics et le démarrage.
func (l *Liste) Taille() int { return len(l.actuel.Load().refuses.empreintes) }

func lireFichier(chemin string) (*ensemble, error) {
	f, err := os.Open(chemin)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	e, err := lire(f)
	if err != nil {
		return nil, fmt.Errorf("%s : %w", chemin, err)
	}
	return e, nil
}

// lire décode un domaine par ligne ; « # » commence un commentaire. Quelques lignes illisibles sont sautées, mais plus
// d'une sur cent, et le fichier entier est refusé : c'est autre chose qu'une liste (une page d'erreur, par exemple).
func lire(r io.Reader) (*ensemble, error) {
	limite := &io.LimitedReader{R: r, N: maxOctets + 1}
	e := &ensemble{graine: maphash.MakeSeed()}
	lignes, invalides := 0, 0
	scanner := bufio.NewScanner(limite) // une ligne de plus de 64 Ko est une erreur
	for scanner.Scan() {
		texte, _, _ := strings.Cut(scanner.Text(), "#")
		texte = strings.TrimSpace(texte)
		if texte == "" {
			continue
		}
		lignes++
		n, err := message.NomDepuisTexte(texte)
		if err != nil || n.Etiquettes() < 2 { // « com » seul couperait la moitié d'Internet
			invalides++
			continue
		}
		e.empreintes = append(e.empreintes, maphash.String(e.graine, string(n.Cle())))
	}
	switch {
	case scanner.Err() != nil:
		return nil, scanner.Err()
	case limite.N <= 0 || len(e.empreintes) > maxDomaines:
		return nil, errors.New("liste trop grosse")
	case invalides*100 > lignes:
		return nil, fmt.Errorf("liste abîmée : %d lignes illisibles sur %d", invalides, lignes)
	}
	slices.Sort(e.empreintes)
	e.empreintes = slices.Clone(slices.Compact(e.empreintes)) // Clone : rend la place réservée en trop par append
	return e, nil
}

// Surveiller recharge la liste quand un fichier change, jusqu'à la fin du contexte. noter reçoit une phrase à chaque
// rechargement, et dit s'il a réussi. Une liste refusée n'est relue que si le fichier change encore.
func (l *Liste) Surveiller(ctx context.Context, intervalle time.Duration, noter func(phrase string, reussi bool)) {
	vu := l.etatFichiers()
	horloge := time.NewTicker(intervalle)
	defer horloge.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-horloge.C:
		}
		etat := l.etatFichiers()
		if etat == vu {
			continue
		}
		vu = etat
		if err := l.Recharger(); err != nil {
			noter(fmt.Sprintf("nouvelle liste refusée, l'ancienne reste : %v", err), false)
		} else {
			noter(fmt.Sprintf("liste rechargée : %d domaines", l.Taille()), true)
		}
	}
}

// etatFichiers résume les deux fichiers : date et taille. Un fichier absent donne un résumé différent.
func (l *Liste) etatFichiers() (etat [2]string) {
	for i, chemin := range []string{l.cheminRefuses, l.cheminExceptions} {
		if info, err := os.Stat(chemin); err == nil {
			etat[i] = fmt.Sprint(info.ModTime().UnixNano(), info.Size())
		}
	}
	return etat
}
