// Tests du cache, avec une horloge que le test avance lui-même : rien n'attend pour de vrai.
package cache

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PiotrGc/racine/internal/fauxdns"
	"github.com/PiotrGc/racine/internal/message"
)

// banc : un cache, son horloge, et une source qui compte ses appels.
type banc struct {
	*Cache
	t       *testing.T
	heure   time.Time
	appels  int
	reponse *message.Message
	err     error
}

func nouveauBanc(t *testing.T, maxOctets int) *banc {
	b := &banc{t: t, heure: time.Unix(1_700_000_000, 0)}
	b.Cache = Nouveau(maxOctets, func() time.Time { return b.heure })
	return b
}

func (b *banc) demander(nom string) (*message.Message, bool) {
	b.t.Helper()
	r, duCache, err := b.Obtenir(b.t.Context(), fauxdns.Question(nom, message.TypeA), func(context.Context, message.Question) (*message.Message, error) {
		b.appels++
		return b.reponse, b.err
	})
	if !errors.Is(err, b.err) {
		b.t.Fatal(err)
	}
	return r, duCache
}

func TestExpiration(t *testing.T) {
	b := nouveauBanc(t, 1<<20)
	b.reponse = &message.Message{Reponses: []message.Enregistrement{
		fauxdns.Ligne("www.exemple.test", message.TypeCNAME, 300, "exemple.test"), fauxdns.Ligne("exemple.test", message.TypeA, 60, "192.0.2.1")}}
	if _, duCache := b.demander("www.exemple.test"); duCache {
		t.Error("première demande : ne peut pas venir du cache")
	}
	b.heure = b.heure.Add(59 * time.Second)
	r, duCache := b.demander("WWW.exemple.test")
	if !duCache || r.Reponses[0].TTL != 241 || r.Reponses[1].TTL != 1 {
		t.Errorf("après 59 s : %v, %v", duCache, r)
	}
	if b.reponse.Reponses[1].TTL != 60 {
		t.Error("la réponse gardée a été modifiée")
	}
	b.heure = b.heure.Add(time.Second)
	if _, duCache := b.demander("www.exemple.test"); duCache || b.appels != 2 {
		t.Errorf("après 60 s, le maillon le plus court a expiré : %d appels", b.appels)
	}
}

// TestDurees : combien de temps se garde chaque sorte de réponse. Encore là juste avant, partie juste après.
func TestDurees(t *testing.T) {
	soa := fauxdns.SOA("exemple.test", 600, 900)
	for _, cas := range []struct {
		quoi    string
		reponse *message.Message
		duree   time.Duration
	}{
		{"TTL d'un an", &message.Message{Reponses: []message.Enregistrement{fauxdns.Ligne("a.test", message.TypeA, 31536000, "192.0.2.1")}}, 24 * time.Hour},
		{"n'existe pas", &message.Message{Code: message.CodeInconnu, Autorites: []message.Enregistrement{soa}}, 600 * time.Second},
		{"existe, mais pas ce type", &message.Message{Autorites: []message.Enregistrement{fauxdns.SOA("exemple.test", 900, 30)}}, 30 * time.Second},
		{"négative d'un jour", &message.Message{Code: message.CodeInconnu, Autorites: []message.Enregistrement{fauxdns.SOA("exemple.test", 86400, 86400)}}, time.Hour},
		{"CNAME vers rien", &message.Message{Code: message.CodeInconnu, Reponses: []message.Enregistrement{fauxdns.Ligne("a.test", message.TypeCNAME, 20, "b.test")}, Autorites: []message.Enregistrement{soa}}, 20 * time.Second},
		{"échec", &message.Message{Code: message.CodeEchec}, 5 * time.Second},
		{"n'existe pas, sans SOA", &message.Message{Code: message.CodeInconnu}, 0},
		{"TTL nul", &message.Message{Reponses: []message.Enregistrement{fauxdns.Ligne("a.test", message.TypeA, 0, "192.0.2.1")}}, 0},
	} {
		b := nouveauBanc(t, 1<<20)
		b.reponse = cas.reponse
		b.demander("a.test")
		if cas.duree > 0 {
			b.heure = b.heure.Add(cas.duree - time.Second)
			if _, duCache := b.demander("a.test"); !duCache {
				t.Errorf("%s : partie avant %v", cas.quoi, cas.duree)
			}
			b.heure = b.heure.Add(time.Second)
		}
		if _, duCache := b.demander("a.test"); duCache {
			t.Errorf("%s : encore là après %v", cas.quoi, cas.duree)
		}
	}
}

func TestErreurGardee(t *testing.T) {
	b := nouveauBanc(t, 1<<20)
	b.err = errors.New("panne")
	b.demander("a.test")
	b.err = nil
	if r, duCache := b.demander("a.test"); !duCache || r.Code != message.CodeEchec || b.appels != 1 {
		t.Errorf("une panne se garde quelques secondes : %v, %d appels", r, b.appels)
	}
}

func TestPlein(t *testing.T) {
	b := nouveauBanc(t, 3000)
	b.reponse = &message.Message{Reponses: []message.Enregistrement{fauxdns.Ligne("a.test", message.TypeA, 60, "192.0.2.1")}}
	b.demander("premier.test")
	for i := range 100 {
		b.demander(fmt.Sprintf("n%d.test", i))
		b.demander("premier.test") // toujours utilisé : ne doit jamais partir
	}
	entrees, octets := b.Etat()
	if octets > 3000 || entrees < 5 || entrees > 15 {
		t.Errorf("%d réponses, %d octets", entrees, octets)
	}
	if b.appels != 101 {
		t.Errorf("%d appels, attendu 101 : la réponse la plus utilisée est partie", b.appels)
	}
	if _, duCache := b.demander("n0.test"); duCache {
		t.Error("la plus ancienne devait partir")
	}
}

// TestTropDeRecherches : la recherche de trop échoue tout de suite, sans être gardée. Une réponse connue, ou une recherche
// déjà lancée, ne compte pas.
func TestTropDeRecherches(t *testing.T) {
	c := Nouveau(1<<20, time.Now)
	lancees, continuer := make(chan struct{}), make(chan struct{})
	bloquer := func(context.Context, message.Question) (*message.Message, error) {
		lancees <- struct{}{}
		<-continuer
		return &message.Message{Reponses: []message.Enregistrement{fauxdns.Ligne("a.test", message.TypeA, 60, "192.0.2.1")}}, nil
	}
	toutDeSuite := func(context.Context, message.Question) (*message.Message, error) {
		return &message.Message{Reponses: []message.Enregistrement{fauxdns.Ligne("a.test", message.TypeA, 60, "192.0.2.1")}}, nil
	}
	connu := fauxdns.Question("connu.test", message.TypeA)
	c.Obtenir(t.Context(), connu, toutDeSuite)
	var tous sync.WaitGroup
	for i := range maxRecherches {
		tous.Go(func() { c.Obtenir(t.Context(), fauxdns.Question(fmt.Sprintf("n%d.test", i), message.TypeA), bloquer) })
		<-lancees
	}
	deTrop := fauxdns.Question("trop.test", message.TypeA)
	if _, _, err := c.Obtenir(t.Context(), deTrop, toutDeSuite); !errors.Is(err, errPlein) {
		t.Errorf("recherche de trop : %v", err)
	}
	if _, duCache, err := c.Obtenir(t.Context(), connu, toutDeSuite); !duCache || err != nil {
		t.Errorf("réponse connue : %v, %v", duCache, err)
	}
	tous.Go(func() {
		if _, _, err := c.Obtenir(t.Context(), fauxdns.Question("n0.test", message.TypeA), toutDeSuite); err != nil {
			t.Errorf("recherche déjà lancée : %v", err)
		}
	})
	time.Sleep(10 * time.Millisecond)
	close(continuer)
	tous.Wait()
	if _, duCache, err := c.Obtenir(t.Context(), deTrop, toutDeSuite); duCache || err != nil {
		t.Errorf("après coup, le nom refusé doit être cherché : %v, %v", duCache, err)
	}
}

// TestDemandesGroupees : vingt demandes en même temps, une seule recherche. Le premier client part avant la réponse.
func TestDemandesGroupees(t *testing.T) {
	c := Nouveau(1<<20, time.Now)
	var appels atomic.Int32
	lancee, continuer := make(chan struct{}), make(chan struct{})
	chercher := func(ctx context.Context, _ message.Question) (*message.Message, error) {
		appels.Add(1)
		close(lancee)
		<-continuer
		return &message.Message{Reponses: []message.Enregistrement{fauxdns.Ligne("a.test", message.TypeA, 60, "192.0.2.1")}}, ctx.Err()
	}
	q := fauxdns.Question("a.test", message.TypeA)
	ctx, partir := context.WithCancel(t.Context())
	var tous sync.WaitGroup
	tous.Go(func() {
		if _, _, err := c.Obtenir(ctx, q, chercher); !errors.Is(err, context.Canceled) {
			t.Errorf("client parti : %v", err)
		}
	})
	<-lancee
	for range 19 {
		tous.Go(func() {
			if r, duCache, err := c.Obtenir(t.Context(), q, chercher); err != nil || !duCache || len(r.Reponses) != 1 {
				t.Errorf("%v, %v, %v", r, duCache, err)
			}
		})
	}
	partir()
	time.Sleep(20 * time.Millisecond)
	close(continuer)
	tous.Wait()
	if n := appels.Load(); n != 1 {
		t.Errorf("%d recherches, attendu 1", n)
	}
}
