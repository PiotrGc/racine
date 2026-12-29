// Tests du service : noms réservés, transmission et pannes.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PiotrGc/racine/internal/blocage"
	"github.com/PiotrGc/racine/internal/cache"
	"github.com/PiotrGc/racine/internal/echange"
	"github.com/PiotrGc/racine/internal/fauxdns"
	"github.com/PiotrGc/racine/internal/message"
	"github.com/PiotrGc/racine/internal/serveur"
)

var client = netip.MustParseAddr("127.0.0.1")

// demander pose une question au service, sans passer par le réseau.
func demander(t *testing.T, s *service, nom string, type_ message.Type) *message.Message {
	t.Helper()
	return s.repondre(t.Context(), client, fauxdns.Question(nom, type_))
}

func TestReserves(t *testing.T) {
	sortis := 0
	s := &service{cache: cache.Nouveau(1<<20, time.Now), compteurs: nouveauxCompteurs(), amont: func(context.Context, message.Question) (*message.Message, error) {
		sortis++
		return &message.Message{}, nil
	}}
	for _, nom := range []string{"pc.lan", "a.b.TEST", "imprimante.local", "1.1.168.192.in-addr.arpa", "1.0.20.172.in-addr.arpa", "1.2.100.100.in-addr.arpa", "x.onion"} {
		if r := demander(t, s, nom, message.TypeA); r.Code != message.CodeInconnu {
			t.Errorf("%s : %v", nom, r.Code)
		}
	}
	if r := demander(t, s, "app.localhost", message.TypeA); len(r.Reponses) != 1 || r.Reponses[0].Valeur() != "127.0.0.1" {
		t.Errorf("localhost A : %v", r)
	}
	if r := demander(t, s, "localhost", message.TypeAAAA); len(r.Reponses) != 1 || r.Reponses[0].Valeur() != "::1" {
		t.Errorf("localhost AAAA : %v", r)
	}
	if sortis != 0 {
		t.Errorf("%d noms réservés envoyés dehors", sortis)
	}
	for _, nom := range []string{"example.org", "montest", "1.1.1.1.in-addr.arpa", "1.0.32.172.in-addr.arpa"} {
		demander(t, s, nom, message.TypeA)
	}
	if sortis != 4 {
		t.Errorf("%d noms ordinaires envoyés, attendu 4", sortis)
	}
}

func TestTransmettre(t *testing.T) {
	var essais atomic.Int32
	resolveur := fauxdns.Lancer(t, "127.0.0.1:0", func(q *message.Message, _ bool) []*message.Message {
		if !q.Recursion {
			t.Error("un résolveur doit recevoir « cherche pour moi »")
		}
		if essais.Add(1) == 1 {
			return nil // le premier paquet se perd
		}
		return []*message.Message{fauxdns.Reponse(q, fauxdns.Ligne("exemple.test", message.TypeA, 60, "192.0.2.1"))}
	})
	s := &service{cache: cache.Nouveau(1<<20, time.Now), compteurs: nouveauxCompteurs(), amont: transmettre(resolveur), sansReserves: true}
	if r := demander(t, s, "exemple.test", message.TypeA); len(r.Reponses) != 1 || essais.Load() != 2 {
		t.Errorf("%v après %d essais", r, essais.Load())
	}
}

// TestDeuxiemeDemande : elle vient du cache, rien ne sort du PC.
func TestDeuxiemeDemande(t *testing.T) {
	sortis := 0
	s := &service{cache: cache.Nouveau(1<<20, time.Now), compteurs: nouveauxCompteurs(), amont: func(context.Context, message.Question) (*message.Message, error) {
		sortis++
		return &message.Message{Reponses: []message.Enregistrement{fauxdns.Ligne("example.org", message.TypeA, 60, "192.0.2.1")}}, nil
	}}
	for range 3 {
		if r := demander(t, s, "example.org", message.TypeA); len(r.Reponses) != 1 {
			t.Errorf("%v", r)
		}
	}
	if p := page(s); !strings.Contains(p, "{resultat=\"cache\"} 2\n") || !strings.Contains(p, "{resultat=\"resolue\"} 1\n") {
		t.Errorf("mal comptées :\n%s", p)
	}
	if sortis != 1 {
		t.Errorf("%d questions sorties, attendu 1", sortis)
	}
}

// TestPanneDeReseau : plus de noms sans réponse que de recherches permises. Ce qui est en cache répond encore, tout de
// suite. Le refus des recherches en trop est vérifié dans internal/cache.
func TestPanneDeReseau(t *testing.T) {
	s := &service{cache: cache.Nouveau(1<<20, time.Now), compteurs: nouveauxCompteurs(), amont: func(ctx context.Context, q message.Question) (*message.Message, error) {
		if q.Nom.Egal(fauxdns.Nom("connu.org")) {
			return &message.Message{Reponses: []message.Enregistrement{fauxdns.Ligne("connu.org", message.TypeA, 300, "192.0.2.1")}}, nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	srv, err := serveur.Ouvrir("127.0.0.1:0", s.repondre)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Servir(t.Context())
	poser := func(nom string) (*message.Message, error) {
		ctx, annuler := context.WithTimeout(t.Context(), 2*time.Second)
		defer annuler()
		return echange.Demander(ctx, srv.Adresse(), fauxdns.Question(nom, message.TypeA), true)
	}
	if _, err := poser("connu.org"); err != nil {
		t.Fatal(err)
	}
	var tous sync.WaitGroup
	for i := range 700 {
		tous.Go(func() { poser(fmt.Sprintf("n%d.org", i)) })
		if i%20 == 0 {
			time.Sleep(5 * time.Millisecond) // sinon le noyau jette une partie de la rafale
		}
	}
	if r, err := poser("connu.org"); err != nil || len(r.Reponses) != 1 {
		t.Errorf("nom en cache pendant la panne : %v, %v", r, err)
	}
	tous.Wait()
}

func TestBlocage(t *testing.T) {
	dossier := t.TempDir()
	refuses, exceptions := filepath.Join(dossier, "refuses"), filepath.Join(dossier, "exceptions")
	for chemin, texte := range map[string]string{refuses: "pub.test\n", exceptions: "permis.example.org\n"} {
		if err := os.WriteFile(chemin, []byte(texte), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	liste, err := blocage.Charger(refuses, exceptions)
	if err != nil {
		t.Fatal(err)
	}
	var sortis []string
	s := &service{sansReserves: true, liste: liste, cache: cache.Nouveau(1<<20, time.Now), compteurs: nouveauxCompteurs(), amont: func(_ context.Context, q message.Question) (*message.Message, error) {
		sortis = append(sortis, q.Nom.String())
		return &message.Message{Reponses: []message.Enregistrement{ // chaque nom est un autre nom de cdn.pub.test
			{Nom: q.Nom, Type: message.TypeCNAME, Classe: 1, TTL: 60, Donnees: []byte(fauxdns.Nom("cdn.pub.test"))},
			fauxdns.Ligne("cdn.pub.test", message.TypeA, 60, "192.0.2.1")}}, nil
	}}
	if r := demander(t, s, "a.pub.test", message.TypeA); r.Code != message.CodeInconnu || len(sortis) != 0 {
		t.Errorf("domaine bloqué : %v, sortis %q", r, sortis)
	}
	for range 2 { // la seconde fois vient du cache : toujours bloquée
		if r := demander(t, s, "stats.example.org", message.TypeA); r.Code != message.CodeInconnu || len(r.Reponses) != 0 {
			t.Errorf("CNAME vers un domaine bloqué : %v", r)
		}
	}
	if !strings.Contains(page(s), "{resultat=\"bloquee\"} 3\n") {
		t.Errorf("blocages mal comptés :\n%s", page(s))
	}
	if r := demander(t, s, "permis.example.org", message.TypeA); len(r.Reponses) != 2 {
		t.Errorf("exception : %v", r)
	}
}

func TestPanne(t *testing.T) {
	s := &service{cache: cache.Nouveau(1<<20, time.Now), compteurs: nouveauxCompteurs(), amont: func(context.Context, message.Question) (*message.Message, error) { return nil, errors.New("panne") }}
	if r := demander(t, s, "example.org", message.TypeA); r.Code != message.CodeEchec || !strings.Contains(page(s), "{resultat=\"echec\"} 1\n") {
		t.Errorf("%v", r)
	}
}

func TestOptions(t *testing.T) {
	for _, o := range []options{{ecouter: "0.0.0.0:0", mode: "resoudre", cacheMo: 1}, {ecouter: "127.0.0.1:0", mode: "transmettre", cacheMo: 1},
		{ecouter: "127.0.0.1:0", mode: "resoudre", amont: "127.0.0.1:53", cacheMo: 1}, {ecouter: "127.0.0.1:0", mode: "autre", cacheMo: 1},
		{ecouter: "127.0.0.1:0", mode: "resoudre", cacheMo: -1}, {ecouter: "127.0.0.1:0", mode: "resoudre", cacheMo: 1, autoriser: "x"},
		{ecouter: "127.0.0.1:0", mode: "resoudre", cacheMo: 1, journal: "x", journalMo: 1}, {ecouter: "127.0.0.1:0", mode: "resoudre", cacheMo: 1, journal: "x", journalMo: 1, journalJours: 366}} {
		if code, err := servir(t.Context(), o); code != 2 || err == nil || !strings.Contains(err.Error(), "adresse") && !strings.Contains(err.Error(), "amont") &&
			!strings.Contains(err.Error(), "cache") && !strings.Contains(err.Error(), "-mode") && !strings.Contains(err.Error(), "-bloquer") && !strings.Contains(err.Error(), "-journal-jours") {
			t.Errorf("%+v : code %d, %v", o, code, err)
		}
	}
}
