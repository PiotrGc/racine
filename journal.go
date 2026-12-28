// Le journal : une ligne JSON par question, pour Sonde. C'est un historique de navigation : lisible par son seul
// propriétaire, borné en taille et en jours, jamais dans le dépôt.
//
//	{"ts":"2026-12-25T12:00:00.123Z","client":"127.0.0.1","nom":"example.org.","type":"A","code":"NOERROR","resultat":"resolue","duree_ms":31.2,"reponses":2}
//
// Le nom vient d'Internet : il est écrit par Nom.String, qui échappe tout octet spécial, puis par encoding/json. Une
// question ne peut donc ni créer une fausse ligne, ni piloter le terminal qui l'affiche.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// ligneJournal est une question et ce que racine en a fait. Sonde dépend de ces noms de champs.
type ligneJournal struct {
	Heure    string   `json:"ts"` // UTC, à la milliseconde
	Client   string   `json:"client"`
	Nom      string   `json:"nom"` // avec son point final
	Type     string   `json:"type"`
	Code     string   `json:"code"`     // NOERROR, NXDOMAIN, SERVFAIL…
	Resultat resultat `json:"resultat"` // voir metriques.go
	DureeMs  float64  `json:"duree_ms"`
	Reponses int      `json:"reponses"` // nombre d'enregistrements rendus
}

// journal écrit dans un fichier. Au-delà de maxOctets, le fichier est renommé en « .1 » (qui remplace le précédent) et
// un neuf commence : deux fois maxOctets au plus sur le disque. Sonde sait suivre ce renommage.
type journal struct {
	chemin    string
	maxOctets int64
	perdues   atomic.Int64 // lignes pas écrites (disque plein), pour /metrics

	mu     sync.Mutex
	f      *os.File
	taille int64
}

func ouvrirJournal(chemin string, maxOctets int64) (*journal, error) {
	j := &journal{chemin: chemin, maxOctets: maxOctets}
	return j, j.ouvrir()
}

// ouvrir reprend le fichier à la fin, ou le crée.
func (j *journal) ouvrir() error {
	f, err := os.OpenFile(j.chemin, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	j.f, j.taille = f, info.Size()
	return nil
}

// tourner renomme le fichier en « .1 » et en commence un neuf. Si le renommage échoue, le fichier fermé refuse la suite :
// la taille reste bornée.
func (j *journal) tourner() error {
	if j.f != nil {
		j.f.Close()
	}
	if err := os.Rename(j.chemin, j.chemin+".1"); err != nil {
		return err
	}
	j.f = nil
	return j.ouvrir()
}

// surveiller efface les vieilles lignes, au démarrage puis toutes les heures, même quand personne ne pose de question.
func (j *journal) surveiller(ctx context.Context, duree time.Duration) {
	for {
		if err := j.vieillir(time.Now(), duree); err != nil {
			noter("journal trop vieux pas effacé : " + err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

// vieillir fait qu'aucune ligne ne dépasse duree. Seul un fichier entier s'efface : le journal tourne donc à la moitié de
// duree, et « .1 » disparaît quand sa première ligne atteint duree. On garde ainsi entre la moitié et la totalité.
// Après un long arrêt, un journal trop vieux fait les deux d'un coup, et part.
func (j *journal) vieillir(maintenant time.Time, duree time.Duration) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if premiere, ok := premiereHeure(j.chemin); ok && maintenant.Sub(premiere) >= duree/2 {
		if err := j.tourner(); err != nil {
			return err
		}
	}
	if premiere, ok := premiereHeure(j.chemin + ".1"); ok && maintenant.Sub(premiere) >= duree {
		return os.Remove(j.chemin + ".1")
	}
	return nil
}

// premiereHeure lit l'heure de la première ligne, la plus vieille. Faux : pas de fichier, ou rien dedans. Une première
// ligne abîmée rend une heure très ancienne : dans le doute, un historique de navigation s'efface.
func premiereHeure(chemin string) (time.Time, bool) {
	f, err := os.Open(chemin)
	if err != nil {
		return time.Time{}, false
	}
	defer f.Close()
	texte, _ := bufio.NewReader(f).ReadBytes('\n')
	if len(texte) == 0 {
		return time.Time{}, false
	}
	var l ligneJournal
	_ = json.Unmarshal(texte, &l) // une ligne abîmée laisse l'heure vide, que Parse refuse
	heure, err := time.Parse(time.RFC3339, l.Heure)
	if err != nil {
		return time.Time{}, true
	}
	return heure, true
}

// ecrire ajoute une ligne. Une panne du disque ne doit pas couper le DNS : la ligne est comptée perdue, rien de plus.
func (j *journal) ecrire(l ligneJournal) {
	texte, err := json.Marshal(l)
	if err != nil {
		j.perdues.Add(1)
		return
	}
	texte = append(texte, '\n')
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.f != nil && j.taille > 0 && j.taille+int64(len(texte)) > j.maxOctets {
		if err := j.tourner(); err != nil {
			j.perdues.Add(1)
			return
		}
	}
	if j.f == nil {
		if err := j.ouvrir(); err != nil {
			j.perdues.Add(1)
			return
		}
	}
	n, err := j.f.Write(texte)
	j.taille += int64(n)
	if err != nil { // disque plein, par exemple
		j.perdues.Add(1)
	}
}
