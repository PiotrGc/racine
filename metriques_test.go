// Tests de la page /metrics et du journal.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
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

// TestJournalVieillit : sur trois semaines d'horloge fausse, aucune ligne ne dépasse 7 jours, même sans question, et les
// 3 derniers jours sont toujours là.
func TestJournalVieillit(t *testing.T) {
	const jour = 24 * time.Hour
	chemin := filepath.Join(t.TempDir(), "racine.log")
	j, err := ouvrirJournal(chemin, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { j.f.Close() }()
	debut := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for h := range 24 * 21 {
		maintenant := debut.Add(time.Duration(h) * time.Hour)
		if err := j.vieillir(maintenant, 7*jour); err != nil {
			t.Fatal(err)
		}
		if h < 24*14 { // les 7 derniers jours : plus une seule question
			j.ecrire(ligneJournal{Heure: maintenant.Format(time.RFC3339), Nom: "example.org."})
		}
		toutes := lignes(t, chemin)
		if _, err := os.Stat(chemin + ".1"); err == nil {
			toutes = append(lignes(t, chemin+".1"), toutes...)
		}
		for _, l := range toutes {
			if heure, _ := time.Parse(time.RFC3339, l.Heure); maintenant.Sub(heure) >= 7*jour {
				t.Fatalf("heure %d : une ligne de %v", h, maintenant.Sub(heure))
			}
		}
		if h < 24*14 && len(toutes) < min(h+1, 3*24) {
			t.Fatalf("heure %d : %d lignes seulement", h, len(toutes))
		}
		if h == 24*21-1 && len(toutes) != 0 {
			t.Errorf("%d lignes restent après 7 jours sans question", len(toutes))
		}
	}
	if j.perdues.Load() != 0 {
		t.Errorf("%d lignes perdues", j.perdues.Load())
	}
}

// TestJournalAgeExact : le contrôle passe toutes les dix minutes, jamais pile à la limite. Aucune ligne ne la dépasse, même
// juste avant le contrôle suivant.
func TestJournalAgeExact(t *testing.T) {
	const duree = 24 * time.Hour
	chemin := filepath.Join(t.TempDir(), "racine.log")
	j, err := ouvrirJournal(chemin, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	debut := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	j.ecrire(ligneJournal{Heure: debut.Format(time.RFC3339), Nom: "vieille."})
	for passage := debut.Add(3 * time.Minute); passage.Before(debut.Add(duree)); passage = passage.Add(controle) {
		if err := j.vieillir(passage, duree); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(chemin + ".1"); err == nil {
		t.Error("la ligne atteint la limite avant le contrôle suivant")
	}
}

// TestJournalHorlogeFausse : l'heure du PC était en avance d'un an. Une fois corrigée, ces lignes ne restent pas un an de
// plus. Une petite avance, elle, n'efface rien.
func TestJournalHorlogeFausse(t *testing.T) {
	maintenant := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for avance, restent := range map[time.Duration]int{365 * 24 * time.Hour: 0, 30 * time.Minute: 1} {
		chemin := filepath.Join(t.TempDir(), "racine.log")
		j, err := ouvrirJournal(chemin, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		j.ecrire(ligneJournal{Heure: maintenant.Add(avance).Format(time.RFC3339), Nom: "futur."})
		if err := j.vieillir(maintenant, 7*24*time.Hour); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(chemin + ".1"); err == nil || len(lignes(t, chemin)) != restent {
			t.Errorf("avance de %v : %d lignes, attendu %d", avance, len(lignes(t, chemin)), restent)
		}
	}
}

// TestJournalPasUnFichier : un tube est refusé au démarrage. L'y lire bloquerait tout le service.
func TestJournalPasUnFichier(t *testing.T) {
	lecture, ecriture, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer lecture.Close()
	defer ecriture.Close()
	if _, err := ouvrirJournal(fmt.Sprintf("/proc/self/fd/%d", ecriture.Fd()), 1<<20); err == nil {
		t.Error("tube accepté")
	}
}

// TestJournalLigneCoupee : une panne a coupé la dernière ligne. La suivante reste entière, au redémarrage comme après une
// écriture ratée.
func TestJournalLigneCoupee(t *testing.T) {
	chemin := filepath.Join(t.TempDir(), "racine.log")
	os.WriteFile(chemin, []byte(`{"nom":"un."}`+"\n"+`{"nom":"cou`), 0o600)
	j, err := ouvrirJournal(chemin, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	j.ecrire(ligneJournal{Nom: "deux."})
	j.f.Close() // le disque lâche : cette ligne est perdue, pas la suivante
	j.ecrire(ligneJournal{Nom: "perdue."})
	j.ecrire(ligneJournal{Nom: "trois."})
	contenu, _ := os.ReadFile(chemin)
	morceaux := strings.Split(string(contenu), "\n")
	if len(morceaux) != 5 || !strings.Contains(morceaux[2], `"deux."`) || !strings.Contains(morceaux[3], `"trois."`) || j.perdues.Load() != 1 {
		t.Errorf("%d perdues :\n%s", j.perdues.Load(), contenu)
	}
	for _, m := range []string{morceaux[2], morceaux[3]} {
		if !json.Valid([]byte(m)) {
			t.Errorf("ligne abîmée : %s", m)
		}
	}
}

// TestJournalReprisTropVieux : racine était arrêté depuis longtemps, ou la première ligne est abîmée. Le vieux journal
// part au démarrage, et le neuf reçoit la suite.
func TestJournalReprisTropVieux(t *testing.T) {
	for _, vieille := range []string{`{"ts":"2026-01-01T00:00:00.000Z","nom":"example.org."}`, `{"ts":"2026-01-`, `{"ts":"hier"}`} {
		chemin := filepath.Join(t.TempDir(), "racine.log")
		os.WriteFile(chemin, []byte(vieille+"\n"), 0o600)
		j, err := ouvrirJournal(chemin, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if err := j.vieillir(time.Now(), 7*24*time.Hour); err != nil {
			t.Fatal(err)
		}
		j.ecrire(ligneJournal{Heure: time.Now().UTC().Format(time.RFC3339), Nom: "neuf."})
		if _, err := os.Stat(chemin + ".1"); err == nil {
			t.Errorf("%s : toujours là", vieille)
		}
		if l := lignes(t, chemin); len(l) != 1 || l[0].Nom != "neuf." {
			t.Errorf("%s : %v", vieille, l)
		}
		j.f.Close()
	}
}
