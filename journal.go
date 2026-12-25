// Le journal : une ligne JSON par question, pour Sonde. C'est un historique de navigation : lisible par son seul
// propriétaire, borné en taille, jamais dans le dépôt.
//
//	{"ts":"2026-12-25T12:00:00.123Z","client":"127.0.0.1","nom":"example.org.","type":"A","code":"NOERROR","resultat":"resolue","duree_ms":31.2,"reponses":2}
//
// Le nom vient d'Internet : il est écrit par Nom.String, qui échappe tout octet spécial, puis par encoding/json. Une
// question ne peut donc ni créer une fausse ligne, ni piloter le terminal qui l'affiche.
package main

import (
	"encoding/json"
	"os"
	"sync"
	"sync/atomic"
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
		j.f.Close()
		if err := os.Rename(j.chemin, j.chemin+".1"); err != nil {
			j.perdues.Add(1) // le fichier fermé refuse la suite : la taille reste bornée
			return
		}
		j.f = nil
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
