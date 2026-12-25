// Ce que racine fait d'une question, une fois reçue par internal/serveur : les noms réservés d'abord, puis la liste de
// blocage, puis le cache, puis la réponse d'un autre serveur.
package main

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	"github.com/PiotrGc/racine/internal/blocage"
	"github.com/PiotrGc/racine/internal/cache"
	"github.com/PiotrGc/racine/internal/echange"
	"github.com/PiotrGc/racine/internal/message"
)

// amont trouve une réponse à l'extérieur : un résolveur choisi (transmettre), ou les serveurs racine.
type amont func(ctx context.Context, q message.Question) (*message.Message, error)

// service répond aux questions.
type service struct {
	amont     amont
	cache     *cache.Cache
	liste     *blocage.Liste // nil : rien n'est bloqué
	journal   *journal       // nil : pas de journal
	compteurs *compteurs
	// sansReserves envoie aussi les noms réservés à l'amont. Pour les tests seulement, qui utilisent « .test ».
	sansReserves bool
}

// repondre est la fonction donnée au serveur. Elle rend toujours un message, compte la question et l'écrit au journal.
func (s *service) repondre(ctx context.Context, client netip.Addr, q message.Question) *message.Message {
	debut := time.Now()
	r, res := s.trouver(ctx, q)
	duree := time.Since(debut)
	s.compteurs.question(res, duree)
	if s.journal != nil {
		s.journal.ecrire(ligneJournal{Heure: debut.UTC().Format("2006-01-02T15:04:05.000Z"), Client: client.Unmap().String(),
			Nom: q.Nom.String(), Type: q.Type.String(), Code: r.Code.String(), Resultat: res,
			DureeMs: float64(duree.Microseconds()) / 1000, Reponses: len(r.Reponses)})
	}
	return r
}

// trouver rend la réponse et dit d'où elle vient. Une panne devient un SERVFAIL.
func (s *service) trouver(ctx context.Context, q message.Question) (*message.Message, resultat) {
	if !s.sansReserves {
		if r := reserve(q); r != nil {
			return r, reservee
		}
	}
	if s.liste != nil && s.liste.Bloque(q.Nom) {
		return refus(), bloquee
	}
	r, garde, err := s.cache.Obtenir(ctx, q, cache.Chercher(s.amont))
	switch {
	case err != nil:
		return &message.Message{Code: message.CodeEchec}, enEchec
	case r.Code != message.CodeOK && r.Code != message.CodeInconnu:
		return r, enEchec
	case s.detourne(q, r):
		return refus(), bloquee
	case garde:
		return r, duCache
	}
	return r, resolue
}

// refus est la réponse à un domaine bloqué : « ce nom n'existe pas ». Le navigateur n'essaie même pas de se connecter.
func refus() *message.Message { return &message.Message{Code: message.CodeInconnu} }

// detourne dit si la réponse mène, par un CNAME, vers un domaine bloqué : stats.example.org qui n'est qu'un autre nom de
// traceur.test. C'est l'astuce habituelle pour échapper aux filtres. Une exception sur le nom demandé passe avant. Le
// contrôle a lieu après le cache : une liste rechargée s'applique tout de suite.
func (s *service) detourne(q message.Question, r *message.Message) bool {
	if s.liste == nil || s.liste.Autorise(q.Nom) {
		return false
	}
	for _, e := range r.Reponses {
		if e.Type != message.TypeCNAME {
			continue
		}
		if cible, ok := e.Cible(); ok && s.liste.Bloque(cible) {
			return true
		}
	}
	return false
}

// transmettre rend un amont qui pose chaque question à un résolveur choisi, avec trois essais : un paquet UDP peut se
// perdre. Un SERVFAIL ou un REFUSED de ce résolveur est une réponse, rendue telle quelle.
func transmettre(resolveur netip.AddrPort) amont {
	return func(ctx context.Context, q message.Question) (r *message.Message, err error) {
		for _, delai := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
			essai, annuler := context.WithTimeout(ctx, delai)
			r, err = echange.Demander(essai, resolveur, q, true)
			annuler()
			if err == nil || ctx.Err() != nil {
				return r, err
			}
		}
		return nil, err
	}
}

// zonesReservees : des noms qui n'existent que sur un réseau local, ou pas du tout (RFC 6761, 6762, 7686, 8375, 9476).
// Les envoyer dehors ne trouverait rien et dévoilerait les noms de mes machines.
var zonesReservees = func() map[message.Nom]bool {
	textes := []string{"test", "invalid", "local", "lan", "internal", "onion", "alt", "home.arpa",
		// Les inverses des adresses privées (RFC 6303) : « qui est 192.168.1.1 ? » ne regarde que mon réseau.
		"10.in-addr.arpa", "168.192.in-addr.arpa", "127.in-addr.arpa", "254.169.in-addr.arpa", "0.in-addr.arpa",
		"c.f.ip6.arpa", "d.f.ip6.arpa", "8.e.f.ip6.arpa", "9.e.f.ip6.arpa", "a.e.f.ip6.arpa", "b.e.f.ip6.arpa"}
	for i := 16; i < 32; i++ {
		textes = append(textes, fmt.Sprintf("%d.172.in-addr.arpa", i))
	}
	for i := 64; i < 128; i++ { // 100.64.0.0/10, les adresses de Tailscale et des opérateurs (RFC 7793)
		textes = append(textes, fmt.Sprintf("%d.100.in-addr.arpa", i))
	}
	zones := map[message.Nom]bool{}
	for _, texte := range textes {
		n, err := message.NomDepuisTexte(texte)
		if err != nil {
			panic(err) // une faute dans la liste ci-dessus
		}
		zones[n] = true
	}
	return zones
}()

const localhost message.Nom = "\x09localhost\x00"

// reserve répond aux noms réservés, ou rend nil si le nom n'en est pas un. localhost est toujours la machine
// elle-même (RFC 6761 § 6.3) ; les autres n'existent pas.
func reserve(q message.Question) *message.Message {
	if q.Nom.Dans(localhost) {
		r := &message.Message{}
		switch q.Type {
		case message.TypeA:
			r.Reponses = []message.Enregistrement{{Nom: q.Nom, Type: q.Type, Classe: q.Classe, TTL: 3600, Donnees: []byte{127, 0, 0, 1}}}
		case message.TypeAAAA:
			r.Reponses = []message.Enregistrement{{Nom: q.Nom, Type: q.Type, Classe: q.Classe, TTL: 3600, Donnees: netip.IPv6Loopback().AsSlice()}}
		}
		return r
	}
	for n := q.Nom.Cle(); n != message.Racine; n = n.Parent() {
		if zonesReservees[n] {
			return &message.Message{Code: message.CodeInconnu}
		}
	}
	return nil
}
