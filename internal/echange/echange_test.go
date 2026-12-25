// Tests de l'échange avec un serveur : bonnes réponses, mensonges, silence, passage en TCP.
package echange_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/PiotrGc/racine/internal/echange"
	"github.com/PiotrGc/racine/internal/fauxdns"
	"github.com/PiotrGc/racine/internal/message"
)

var (
	question = fauxdns.Question("exemple.test", message.TypeA)
	vraie    = fauxdns.Ligne("exemple.test", message.TypeA, 60, "192.0.2.1")
	fausse   = fauxdns.Ligne("exemple.test", message.TypeA, 60, "203.0.113.66")
)

// demander lance un faux serveur et lui pose la question, avec un délai court.
func demander(t *testing.T, repondre fauxdns.Repondre) (*message.Message, error) {
	t.Helper()
	ctx, annuler := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer annuler()
	return echange.Demander(ctx, fauxdns.Lancer(t, "127.0.0.1:0", repondre), question, true)
}

func TestMensongesIgnores(t *testing.T) {
	for quoi, mentir := range map[string]func(r *message.Message){
		"mauvais identifiant": func(r *message.Message) { r.ID++ },
		"autre question": func(r *message.Message) {
			r.Questions = []message.Question{fauxdns.Question("autre.test", message.TypeA)}
		},
		"autre type": func(r *message.Message) {
			r.Questions = []message.Question{fauxdns.Question("exemple.test", message.TypeAAAA)}
		},
		"sans question":   func(r *message.Message) { r.Questions = nil },
		"pas une réponse": func(r *message.Message) { r.Reponse = false },
	} {
		mensonge := func(q *message.Message) *message.Message {
			r := fauxdns.Reponse(q, fausse)
			mentir(r)
			return r
		}
		// Le mensonge arrive d'abord : il est ignoré, et la vraie réponse est prise.
		r, err := demander(t, func(q *message.Message, _ bool) []*message.Message {
			return []*message.Message{mensonge(q), fauxdns.Reponse(q, vraie)}
		})
		if err != nil || r.Reponses[0].Valeur() != "192.0.2.1" {
			t.Errorf("%s : %v, %v", quoi, r, err)
		}
		// Le mensonge seul : rien n'est accepté, le délai finit.
		if r, err := demander(t, func(q *message.Message, _ bool) []*message.Message { return []*message.Message{mensonge(q)} }); err == nil {
			t.Errorf("%s, seul : accepté : %v", quoi, r)
		}
	}
}

func TestMuet(t *testing.T) {
	debut := time.Now()
	if _, err := demander(t, func(*message.Message, bool) []*message.Message { return nil }); err == nil {
		t.Error("un serveur muet doit donner une erreur")
	}
	if duree := time.Since(debut); duree > 2*time.Second {
		t.Errorf("délai pas respecté : %v", duree)
	}
}

func TestCoupeePuisTCP(t *testing.T) {
	r, err := demander(t, func(q *message.Message, tcp bool) []*message.Message {
		if taille, ok := q.EDNS(); !ok || taille != message.TailleUDP {
			t.Errorf("EDNS attendu à %d, reçu %d", message.TailleUDP, taille)
		}
		if !tcp {
			r := fauxdns.Reponse(q)
			r.Coupe = true
			return []*message.Message{r}
		}
		return []*message.Message{fauxdns.Reponse(q, vraie)}
	})
	if err != nil || len(r.Reponses) != 1 {
		t.Errorf("%v, %v", r, err)
	}
}

func TestMensongeEnTCP(t *testing.T) {
	_, err := demander(t, func(q *message.Message, tcp bool) []*message.Message {
		r := fauxdns.Reponse(q, fausse)
		r.Coupe = !tcp
		if tcp {
			r.ID++
		}
		return []*message.Message{r}
	})
	if err == nil {
		t.Error("mauvais identifiant accepté en TCP")
	}
}

func TestServeurSansEDNS(t *testing.T) {
	r, err := demander(t, func(q *message.Message, _ bool) []*message.Message {
		if _, ok := q.EDNS(); ok {
			return []*message.Message{{ID: q.ID, Reponse: true, Code: message.CodeFormat}}
		}
		return []*message.Message{fauxdns.Reponse(q, vraie)}
	})
	if err != nil || r.Code != message.CodeOK || len(r.Reponses) != 1 {
		t.Errorf("%v, %v", r, err)
	}
}

// TestImprevisible : l'identifiant change d'une question à l'autre. Le port source, lui, vient du noyau.
func TestImprevisible(t *testing.T) {
	var mu sync.Mutex
	ids := map[uint16]bool{}
	for range 20 {
		demander(t, func(q *message.Message, _ bool) []*message.Message {
			mu.Lock()
			defer mu.Unlock()
			ids[q.ID] = true
			return []*message.Message{fauxdns.Reponse(q, vraie)}
		})
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ids) < 15 {
		t.Errorf("%d identifiants différents sur 20", len(ids))
	}
}
