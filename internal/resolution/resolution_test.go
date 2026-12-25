// Tests de la résolution, sur une fausse hiérarchie locale : 127.0.0.2 joue la racine, 127.0.0.3 « .test », et les
// suivants des domaines. Aucun paquet ne sort de la machine.
package resolution

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PiotrGc/racine/internal/fauxdns"
	"github.com/PiotrGc/racine/internal/message"
)

const (
	a, ns, cname = message.TypeA, message.TypeNS, message.TypeCNAME
)

// monde est un faux Internet : des serveurs, tous sur le même port, chacun à son adresse.
type monde struct {
	t        *testing.T
	port     uint16
	resolv   *Resolveur
	mu       sync.Mutex
	demandes []string // « adresse question », dans l'ordre
}

func nouveauMonde(t *testing.T) *monde {
	m := &monde{t: t}
	m.resolv = &Resolveur{racines: []netip.Addr{netip.MustParseAddr("127.0.0.2")}, zones: map[message.Nom]*zone{}}
	return m
}

// serveur ajoute un serveur au monde. Le premier choisit le port, les autres le reprennent.
func (m *monde) serveur(adresse string, repondre fauxdns.Repondre) {
	m.t.Helper()
	reelle := fauxdns.Lancer(m.t, fmt.Sprintf("%s:%d", adresse, m.port), func(q *message.Message, tcp bool) []*message.Message {
		m.mu.Lock()
		m.demandes = append(m.demandes, adresse+" "+q.Questions[0].String())
		m.mu.Unlock()
		if q.Recursion {
			m.t.Error("« cherche pour moi » ne se demande pas à un serveur qui fait autorité")
		}
		return repondre(q, tcp)
	})
	m.port, m.resolv.port = reelle.Port(), reelle.Port()
}

func (m *monde) demander(nom string, type_ message.Type) (*message.Message, error) {
	m.t.Helper()
	ctx, annuler := context.WithTimeout(m.t.Context(), 8*time.Second)
	defer annuler()
	return m.resolv.Resoudre(ctx, fauxdns.Question(nom, type_))
}

// recues rend et oublie les questions reçues par les serveurs.
func (m *monde) recues() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.demandes
	m.demandes = nil
	return d
}

// autorite joue un serveur honnête d'une zone : ses lignes, et ses délégations (des lignes NS, avec leurs glues).
func autorite(zone string, lignes ...message.Enregistrement) fauxdns.Repondre {
	apex := fauxdns.Nom(zone)
	return func(q *message.Message, _ bool) []*message.Message {
		voulu := q.Questions[0]
		r := fauxdns.Reponse(q)
		for _, l := range lignes { // sous une délégation ?
			if l.Type == ns && !l.Nom.Egal(apex) && voulu.Nom.Dans(l.Nom) {
				r.Autorite = false
				r.Autorites = append(r.Autorites, l)
				cible, _ := l.Cible()
				for _, glue := range lignes {
					if glue.Type == a && glue.Nom.Egal(cible) {
						r.Additionnels = append(r.Additionnels, glue)
					}
				}
			}
		}
		if !r.Autorite {
			return []*message.Message{r}
		}
		existe := voulu.Nom.Egal(apex)
		for _, l := range lignes {
			existe = existe || l.Nom.Dans(voulu.Nom)
			if l.Nom.Egal(voulu.Nom) && (l.Type == voulu.Type || l.Type == cname) {
				r.Reponses = append(r.Reponses, l)
			}
		}
		if len(r.Reponses) == 0 {
			r.Autorites = []message.Enregistrement{fauxdns.SOA(zone, 300, 60)}
			if !existe {
				r.Code = message.CodeInconnu
			}
		}
		return []*message.Message{r}
	}
}

func muet(*message.Message, bool) []*message.Message { return nil }

// ligne raccourcit fauxdns.Ligne : une heure de durée de vie.
func ligne(nom string, t message.Type, valeur string) message.Enregistrement {
	return fauxdns.Ligne(nom, t, 3600, valeur)
}

// hierarchie : racine → test → exemple.test, et autre.test dont le serveur n'a pas de glue.
func hierarchie(t *testing.T) *monde {
	m := nouveauMonde(t)
	m.serveur("127.0.0.2", autorite(".", ligne("test", ns, "ns.test"), ligne("ns.test", a, "127.0.0.3")))
	m.serveur("127.0.0.3", autorite("test",
		ligne("exemple.test", ns, "ns.exemple.test"), ligne("ns.exemple.test", a, "127.0.0.4"),
		ligne("autre.test", ns, "hote.exemple.test")))
	m.serveur("127.0.0.4", func(q *message.Message, tcp bool) []*message.Message {
		if q.Questions[0].Nom.Dans(fauxdns.Nom("autre.test")) {
			return autorite("autre.test", ligne("www.autre.test", a, "192.0.2.20"))(q, tcp)
		}
		return autorite("exemple.test", ligne("www.exemple.test", a, "192.0.2.10"), ligne("hote.exemple.test", a, "127.0.0.4"),
			ligne("alias.exemple.test", cname, "www.autre.test"), ligne("boucle.exemple.test", cname, "boucle2.exemple.test"),
			ligne("boucle2.exemple.test", cname, "boucle.exemple.test"))(q, tcp)
	})
	return m
}

func TestDepuisLaRacine(t *testing.T) {
	m := hierarchie(t)
	r, err := m.demander("www.exemple.test", a)
	if err != nil || len(r.Reponses) != 1 || r.Reponses[0].Valeur() != "192.0.2.10" {
		t.Fatalf("%v, %v", r, err)
	}
	if d := m.recues(); !strings.HasPrefix(d[0], "127.0.0.2 ") || !strings.HasPrefix(d[len(d)-1], "127.0.0.4 ") {
		t.Errorf("chemin : %q", d)
	}
	// La seconde question du même domaine va droit au bon serveur.
	if r, err := m.demander("rien.exemple.test", a); err != nil || r.Code != message.CodeInconnu || len(r.Autorites) != 1 {
		t.Errorf("nom inconnu : %v, %v", r, err)
	}
	if r, err := m.demander("www.exemple.test", message.TypeAAAA); err != nil || r.Code != message.CodeOK || len(r.Reponses) != 0 || len(r.Autorites) != 1 {
		t.Errorf("pas d'IPv6 : %v, %v", r, err)
	}
	for _, d := range m.recues() {
		if !strings.HasPrefix(d, "127.0.0.4 ") {
			t.Errorf("délégation oubliée : %q", d)
		}
	}
}

func TestCNAME(t *testing.T) {
	m := hierarchie(t)
	// alias.exemple.test → www.autre.test, dont le serveur est donné sans adresse : il faut aussi la chercher.
	r, err := m.demander("alias.exemple.test", a)
	if err != nil || len(r.Reponses) != 2 || r.Reponses[1].Valeur() != "192.0.2.20" {
		t.Errorf("%v, %v", r, err)
	}
	if r, err := m.demander("alias.exemple.test", cname); err != nil || len(r.Reponses) != 1 {
		t.Errorf("CNAME demandé pour lui-même : %v, %v", r, err)
	}
	if _, err := m.demander("boucle.exemple.test", a); !errors.Is(err, errCNAME) {
		t.Errorf("boucle de CNAME : %v", err)
	}
}

// TestServeurSuivant : un serveur muet, un qui refuse, un qui ne fait pas autorité, et le bon.
func TestServeurSuivant(t *testing.T) {
	m := nouveauMonde(t)
	m.serveur("127.0.0.2", autorite(".",
		ligne("test", ns, "ns1.test"), ligne("test", ns, "ns2.test"), ligne("test", ns, "ns3.test"), ligne("test", ns, "ns4.test"),
		ligne("ns1.test", a, "127.0.0.3"), ligne("ns2.test", a, "127.0.0.4"), ligne("ns3.test", a, "127.0.0.5"), ligne("ns4.test", a, "127.0.0.6")))
	m.serveur("127.0.0.3", muet)
	m.serveur("127.0.0.4", func(q *message.Message, _ bool) []*message.Message {
		r := fauxdns.Reponse(q)
		r.Code = message.CodeRefuse
		return []*message.Message{r}
	})
	m.serveur("127.0.0.5", func(q *message.Message, _ bool) []*message.Message {
		r := fauxdns.Reponse(q, ligne("www.test", a, "203.0.113.66"))
		r.Autorite = false
		return []*message.Message{r}
	})
	m.serveur("127.0.0.6", autorite("test", ligne("www.test", a, "192.0.2.10")))
	r, err := m.demander("www.test", a)
	if err != nil || r.Reponses[0].Valeur() != "192.0.2.10" {
		t.Errorf("%v, %v", r, err)
	}
}

// TestDelegationsPiegees : des renvois qui ne descendent pas. Aucun n'est suivi, et la question finit vite en erreur.
func TestDelegationsPiegees(t *testing.T) {
	for quoi, vers := range map[string]string{"vers elle-même": "test", "vers le haut": ".", "vers une autre branche": "banque.test"} {
		m := nouveauMonde(t)
		m.serveur("127.0.0.2", autorite(".", ligne("test", ns, "ns.test"), ligne("ns.test", a, "127.0.0.3")))
		m.serveur("127.0.0.3", func(q *message.Message, _ bool) []*message.Message {
			r := fauxdns.Reponse(q)
			r.Autorite = false
			r.Autorites = []message.Enregistrement{ligne(vers, ns, "ns.test")}
			r.Additionnels = []message.Enregistrement{ligne("ns.test", a, "127.0.0.3")}
			return []*message.Message{r}
		})
		if r, err := m.demander("www.exemple.test", a); err == nil {
			t.Errorf("%s : %v", quoi, r)
		}
		if n := len(m.recues()); n > 3 {
			t.Errorf("%s : %d requêtes", quoi, n)
		}
	}
}

// TestServeursCroises : a.test est servi par ns.b.test et b.test par ns.a.test, sans aucune adresse.
func TestServeursCroises(t *testing.T) {
	m := nouveauMonde(t)
	m.serveur("127.0.0.2", autorite(".", ligne("test", ns, "ns.test"), ligne("ns.test", a, "127.0.0.3")))
	m.serveur("127.0.0.3", autorite("test", ligne("a.test", ns, "ns.b.test"), ligne("b.test", ns, "ns.a.test")))
	if _, err := m.demander("www.a.test", a); err == nil {
		t.Error("résolu, alors qu'aucun serveur n'a d'adresse")
	}
	if n := len(m.recues()); n > 20 {
		t.Errorf("%d requêtes", n)
	}
}

func TestTrace(t *testing.T) {
	m := hierarchie(t)
	var etapes []string
	m.resolv.suivre = func(s string) { etapes = append(etapes, s) }
	if _, err := m.demander("www.exemple.test", a); err != nil {
		t.Fatal(err)
	}
	texte := strings.Join(etapes, "\n")
	for _, attendu := range []string{"voir test.", "voir exemple.test.", "A 192.0.2.10"} {
		if !strings.Contains(texte, attendu) {
			t.Errorf("%q absent de :\n%s", attendu, texte)
		}
	}
}

func TestRacines(t *testing.T) {
	if n := len(slices.Compact(slices.Clone(Racines))); n != 13 {
		t.Errorf("%d serveurs racine", n)
	}
}
