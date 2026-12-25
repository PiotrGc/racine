// Tests de la page /metrics et du journal.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PiotrGc/racine/internal/cache"
	"github.com/PiotrGc/racine/internal/message"
)

func page(s *service) string {
	var b bytes.Buffer
	s.ecrireMetriques(&b)
	return b.String()
}

func TestMetriques(t *testing.T) {
	s := &service{cache: cache.Nouveau(1<<20, time.Now), compteurs: nouveauxCompteurs()}
	if p := page(s); !strings.Contains(p, "racine_questions_total{resultat=\"bloquee\"} 0\n") {
		t.Errorf("les séries doivent exister dès le départ :\n%s", p)
	}
	s.compteurs.question(resolue, 30*time.Millisecond)
	s.compteurs.question(resolue, 11*time.Second)
	s.compteurs.question(duCache, time.Second) // ne compte pas dans les durées
	s.compteurs.recharge(false)
	p := page(s)
	for _, ligne := range []string{
		`racine_questions_total{resultat="resolue"} 2`, `racine_questions_total{resultat="cache"} 1`,
		`racine_recherche_seconds_bucket{le="0.025"} 0`, `racine_recherche_seconds_bucket{le="0.05"} 1`,
		`racine_recherche_seconds_bucket{le="10"} 1`, `racine_recherche_seconds_bucket{le="+Inf"} 2`,
		`racine_recherche_seconds_sum 11.03`, `racine_recherche_seconds_count 2`,
		`racine_liste_rechargements_total{resultat="refuse"} 1`, `racine_cache_entrees 0`, `racine_journal_lignes_perdues_total 0`,
	} {
		if !strings.Contains(p, ligne+"\n") {
			t.Errorf("%s absent de :\n%s", ligne, p)
		}
	}
}

// lignes relit un journal. Chaque ligne doit être un JSON complet.
func lignes(t *testing.T, chemin string) (toutes []ligneJournal) {
	t.Helper()
	f, err := os.Open(chemin)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for s := bufio.NewScanner(f); s.Scan(); {
		var l ligneJournal
		if err := json.Unmarshal(s.Bytes(), &l); err != nil {
			t.Fatalf("%q : %v", s.Text(), err)
		}
		toutes = append(toutes, l)
	}
	return toutes
}

func TestJournalEchappe(t *testing.T) {
	chemin := filepath.Join(t.TempDir(), "racine.log")
	j, err := ouvrirJournal(chemin, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	s := &service{cache: cache.Nouveau(1<<20, time.Now), compteurs: nouveauxCompteurs(), journal: j}
	// Un nom fait pour casser la ligne et en fabriquer une fausse, dans une zone réservée : rien ne sort.
	piege := message.Nom("\x07\"}\n{x:\x1b\x04test\x00")
	s.repondre(t.Context(), client, message.Question{Nom: piege, Type: message.TypeTXT, Classe: 1})
	demander(t, s, "pc.lan", message.TypeA)
	toutes := lignes(t, chemin)
	if len(toutes) != 2 {
		t.Fatalf("%d lignes, attendu 2", len(toutes))
	}
	if l := toutes[0]; l.Nom != `\034\125\010\123x\058\027.test.` || l.Type != "TXT" || l.Code != "NXDOMAIN" || l.Resultat != reservee || l.Client != "127.0.0.1" {
		t.Errorf("%+v", l)
	}
	if _, err := time.Parse(time.RFC3339, toutes[0].Heure); err != nil || !strings.HasSuffix(toutes[0].Heure, "Z") {
		t.Errorf("heure : %q", toutes[0].Heure)
	}
	if info, _ := os.Stat(chemin); info.Mode().Perm() != 0o600 {
		t.Errorf("droits du journal : %v", info.Mode())
	}
	if !strings.Contains(page(s), "racine_questions_total{resultat=\"reservee\"} 2\n") {
		t.Error("questions pas comptées")
	}
}

func TestJournalTourne(t *testing.T) {
	chemin := filepath.Join(t.TempDir(), "racine.log")
	for range 2 { // la seconde fois, racine redémarre et reprend le fichier existant
		j, err := ouvrirJournal(chemin, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for range 50 {
			j.ecrire(ligneJournal{Nom: "example.org.", Type: "A"})
			for _, f := range []string{chemin, chemin + ".1"} {
				if info, err := os.Stat(f); err == nil && info.Size() > 1000 {
					t.Fatalf("%s : %d octets", f, info.Size())
				}
			}
		}
		if len(lignes(t, chemin)) == 0 || len(lignes(t, chemin+".1")) == 0 || j.perdues.Load() != 0 {
			t.Errorf("%d lignes perdues", j.perdues.Load())
		}
	}
}

// TestJournalEnPanne : le disque refuse d'écrire, les réponses continuent et les lignes perdues sont comptées.
func TestJournalEnPanne(t *testing.T) {
	j, err := ouvrirJournal(filepath.Join(t.TempDir(), "racine.log"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	j.f.Close()
	s := &service{cache: cache.Nouveau(1<<20, time.Now), compteurs: nouveauxCompteurs(), journal: j}
	if r := demander(t, s, "localhost", message.TypeA); len(r.Reponses) != 1 {
		t.Errorf("%v", r)
	}
	if !strings.Contains(page(s), "racine_journal_lignes_perdues_total 1\n") {
		t.Error("ligne perdue pas comptée")
	}
}
