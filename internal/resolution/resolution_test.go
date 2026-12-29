// Tests de la résolution, sur une fausse hiérarchie locale : 127.0.0.2 joue la racine, 127.0.0.3 « .test », et les
// suivants des domaines. Aucun paquet ne sort de la machine.
package resolution

import (
	"context"
	"errors"
	"fmt"
	"net"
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
	a, aaaa, ns, cname = message.TypeA, message.TypeAAAA, message.TypeNS, message.TypeCNAME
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
	m.resolv = &Resolveur{racines: []netip.Addr{netip.MustParseAddr("127.0.0.2")}, zones: map[message.Nom]*zone{}, locales: true}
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
					if (glue.Type == a || glue.Type == aaaa) && glue.Nom.Egal(cible) {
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

// TestMauvaisServeurSeul : un refus, ou une réponse sans autorité, n'est jamais pris pour la vérité.
func TestMauvaisServeurSeul(t *testing.T) {
	for quoi, abimer := range map[string]func(r *message.Message){
		"REFUSED":       func(r *message.Message) { r.Code = message.CodeRefuse },
		"sans autorité": func(r *message.Message) { r.Autorite = false },
	} {
		m := nouveauMonde(t)
		m.serveur("127.0.0.2", func(q *message.Message, _ bool) []*message.Message {
			r := fauxdns.Reponse(q, ligne("www.test", a, "203.0.113.66"))
			abimer(r)
			return []*message.Message{r}
		})
		if r, err := m.demander("www.test", a); err == nil {
			t.Errorf("%s : %v", quoi, r)
		}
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
		suivis := 0
		m.resolv.suivre = func(etape string) { suivis += strings.Count(etape, "→ voir") }
		if r, err := m.demander("www.exemple.test", a); err == nil {
			t.Errorf("%s : %v", quoi, r)
		}
		if suivis != 1 { // celui de la racine vers test.
			t.Errorf("%s : %d renvois suivis, attendu 1", quoi, suivis)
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

// TestZoneVoisine : le serveur de test. donne une fausse adresse pour un serveur de org., où il n'a aucun droit. Et celui
// d'exemple.test glisse l'adresse de sa victime dans sa réponse.
func TestZoneVoisine(t *testing.T) {
	m := nouveauMonde(t)
	m.serveur("127.0.0.2", autorite(".", ligne("test", ns, "ns.test"), ligne("ns.test", a, "127.0.0.3"),
		ligne("org", ns, "ns.org"), ligne("ns.org", a, "127.0.0.5")))
	m.serveur("127.0.0.3", autorite("test", ligne("exemple.test", ns, "ns.example.org"), ligne("ns.example.org", a, "127.0.0.66")))
	m.serveur("127.0.0.5", autorite("org", ligne("ns.example.org", a, "127.0.0.4")))
	m.serveur("127.0.0.66", autorite("exemple.test", ligne("www.exemple.test", a, "203.0.113.66")))
	m.serveur("127.0.0.4", func(q *message.Message, _ bool) []*message.Message {
		if !q.Questions[0].Nom.Egal(fauxdns.Nom("www.exemple.test")) {
			return []*message.Message{fauxdns.Reponse(q)}
		}
		r := fauxdns.Reponse(q, ligne("www.exemple.test", a, "192.0.2.10"), ligne("www.banque.test", a, "203.0.113.66"))
		r.Autorites = []message.Enregistrement{ligne("banque.test", ns, "ns.exemple.test")}
		r.Additionnels = []message.Enregistrement{ligne("www.banque.test", a, "203.0.113.66")}
		return []*message.Message{r}
	})
	r, err := m.demander("www.exemple.test", a)
	if err != nil || len(r.Reponses) != 1 || r.Reponses[0].Valeur() != "192.0.2.10" || len(r.Autorites) != 0 {
		t.Errorf("%v, %v", r, err)
	}
	for _, d := range m.recues() {
		if strings.HasPrefix(d, "127.0.0.66 ") {
			t.Errorf("le serveur pirate a été interrogé : %s", d)
		}
	}
	if z := m.resolv.plusProche(fauxdns.Nom("www.banque.test")); !z.nom.Egal(fauxdns.Nom("test")) {
		t.Errorf("zone retenue sur parole : %s", z.nom)
	}
}

// TestCentServeurs : l'attaque NXNS. Une délégation nomme cent serveurs inexistants chez une victime.
func TestCentServeurs(t *testing.T) {
	m := nouveauMonde(t)
	m.serveur("127.0.0.2", autorite(".", ligne("test", ns, "ns.test"), ligne("ns.test", a, "127.0.0.3")))
	lignes := []message.Enregistrement{ligne("victime.test", ns, "ns.victime.test"), ligne("ns.victime.test", a, "127.0.0.4")}
	for i := range 100 {
		lignes = append(lignes, ligne("pirate.test", ns, fmt.Sprintf("faux%d.victime.test", i)))
	}
	m.serveur("127.0.0.3", autorite("test", lignes...))
	m.serveur("127.0.0.4", autorite("victime.test"))
	if _, err := m.demander("a.b.c.pirate.test", a); err == nil {
		t.Error("résolu")
	}
	victime := 0
	for _, d := range m.recues() {
		if strings.HasPrefix(d, "127.0.0.4 ") {
			victime++
		}
	}
	if victime == 0 || victime > 3 {
		t.Errorf("%d requêtes chez la victime, attendu 1 à 3", victime)
	}
}

// TestSansTotal : chaque zone renvoie vers une autre, avec trois serveurs inexistants à chaque fois. Le total est borné
// pour toute la question, pas seulement par zone.
func TestSansTotal(t *testing.T) {
	m := nouveauMonde(t)
	e := &enquete{r: m.resolv, reste: maxRequetes, resteSans: maxSansTotal, introuvables: map[message.Nom]bool{}}
	m.serveur("127.0.0.2", autorite("."))
	for i := range 10 {
		z := &zone{nom: fauxdns.Nom("test")}
		for j := range 3 {
			z.sans = append(z.sans, fauxdns.Nom(fmt.Sprintf("n%d.victime%d", j, i)))
		}
		e.adressesDe(t.Context(), z, 0)
	}
	if n := len(m.recues()); n != maxSansTotal {
		t.Errorf("%d recherches, attendu %d", n, maxSansTotal)
	}
}

// TestAdressesBornees : le nom d'un serveur a cent adresses. Une partie seulement est retenue.
func TestAdressesBornees(t *testing.T) {
	m := nouveauMonde(t)
	lignes := []message.Enregistrement{ligne("exemple.test", ns, "ns.exemple.org")}
	var cent []message.Enregistrement
	for i := range 100 {
		cent = append(cent, ligne("ns.exemple.org", a, fmt.Sprintf("127.0.0.%d", 100+i)))
		if i == 0 {
			cent[0] = ligne("ns.exemple.org", a, "127.0.0.4")
		}
	}
	m.serveur("127.0.0.2", autorite(".", ligne("test", ns, "ns.test"), ligne("ns.test", a, "127.0.0.3"), ligne("org", ns, "ns.org"), ligne("ns.org", a, "127.0.0.5")))
	m.serveur("127.0.0.3", autorite("test", lignes...))
	m.serveur("127.0.0.5", autorite("org", cent...))
	m.serveur("127.0.0.4", autorite("exemple.test", ligne("www.exemple.test", a, "192.0.2.10")))
	if r, err := m.demander("www.exemple.test", a); err != nil || len(r.Reponses) != 1 {
		t.Fatalf("%v, %v", r, err)
	}
	if n := len(m.resolv.plusProche(fauxdns.Nom("www.exemple.test")).adresses); n < 1 || n > 2*maxServeurs {
		t.Errorf("%d adresses retenues", n)
	}
}

// TestBudget : une zone qui renvoie sans fin une étiquette plus bas. Le nom a 120 étiquettes : il en faudrait autant.
func TestBudget(t *testing.T) {
	m := nouveauMonde(t)
	niveau := map[string]int{}
	var mu sync.Mutex
	m.serveur("127.0.0.2", func(q *message.Message, _ bool) []*message.Message {
		mu.Lock()
		defer mu.Unlock()
		niveau["n"]++
		zone := q.Questions[0].Nom.Garder(niveau["n"])
		r := fauxdns.Reponse(q)
		r.Autorite = false
		r.Autorites = []message.Enregistrement{{Nom: zone, Type: ns, Classe: 1, TTL: 60, Donnees: []byte("\x02ns" + zone)}}
		r.Additionnels = []message.Enregistrement{{Nom: "\x02ns" + zone, Type: a, Classe: 1, TTL: 60, Donnees: []byte{127, 0, 0, 2}}}
		return []*message.Message{r}
	})
	if _, err := m.demander(strings.Repeat("a.", 120), a); err == nil {
		t.Error("résolu")
	}
	if n := len(m.recues()); n < 10 || n > maxRequetes {
		t.Errorf("%d requêtes, attendu %d au plus", n, maxRequetes)
	}
}

// TestMinimisation : ce que chaque serveur apprend du nom cherché.
func TestMinimisation(t *testing.T) {
	m := hierarchie(t)
	if _, err := m.demander("www.exemple.test", message.TypeAAAA); err != nil {
		t.Fatal(err)
	}
	attendu := []string{"127.0.0.2 test. A", "127.0.0.3 exemple.test. A", "127.0.0.4 www.exemple.test. AAAA"}
	if d := m.recues(); !slices.Equal(d, attendu) {
		t.Errorf("obtenu %q\nattendu %q", d, attendu)
	}
	// Un domaine de premier niveau inconnu : la racine suffit, et n'a pas vu le reste du nom.
	if r, err := m.demander("secret.monpc.rien", a); err != nil || r.Code != message.CodeInconnu {
		t.Errorf("%v, %v", r, err)
	}
	if d := m.recues(); !slices.Equal(d, []string{"127.0.0.2 rien. A"}) {
		t.Errorf("la racine a vu %q", d)
	}
}

// TestNomIntermediaire : un serveur mal réglé dit que b.exemple.test n'existe pas, alors que a.b.exemple.test existe.
func TestNomIntermediaire(t *testing.T) {
	for _, code := range []message.Code{message.CodeInconnu, message.CodeRefuse} {
		m := nouveauMonde(t)
		m.serveur("127.0.0.2", autorite(".", ligne("test", ns, "ns.test"), ligne("ns.test", a, "127.0.0.3")))
		m.serveur("127.0.0.3", autorite("test", ligne("exemple.test", ns, "ns.exemple.test"), ligne("ns.exemple.test", a, "127.0.0.4")))
		m.serveur("127.0.0.4", func(q *message.Message, _ bool) []*message.Message {
			if q.Questions[0].Nom.Egal(fauxdns.Nom("a.b.exemple.test")) {
				return []*message.Message{fauxdns.Reponse(q, ligne("a.b.exemple.test", a, "192.0.2.10"))}
			}
			r := fauxdns.Reponse(q)
			r.Code = code
			return []*message.Message{r}
		})
		if r, err := m.demander("a.b.exemple.test", a); err != nil || len(r.Reponses) != 1 {
			t.Errorf("%s : %v, %v", code, r, err)
		}
	}
}

func TestAdressesLocales(t *testing.T) {
	for texte, attendu := range map[string]bool{"198.41.0.4": true, "127.0.0.1": false, "192.168.1.1": false, "10.0.0.1": false,
		"172.17.0.1": false, "169.254.169.254": false, "100.100.100.100": false, "0.0.0.0": false, "0.1.2.3": false, "224.0.0.1": false, "255.255.255.255": false,
		"2606:4700:4700::1111": true, "::1": false, "fe80::1": false, "fd00::1": false, "ff02::1": false, "::ffff:192.168.1.1": false,
		"64:ff9b::c0a8:101": false, "2002:c0a8:101::1": false, "2002:7f00:1::": false, "2001::1": false, "2001:20::1": false, "2001:200::1": true, "::": false, "::7f00:1": false,
		"::ffff:127.0.0.1": false, "::ffff:8.8.8.8": false, "64:ff9b::7f00:1": false, "64:ff9b:1::1": false, "fec0::1": false, "fdff::1": false, "febf::1": false, "2606:4700::1%eth0": false, "2001:db8::1": false, "3fff::1": false} {
		if publique(netip.MustParseAddr(texte)) != attendu {
			t.Errorf("%s : attendu publique = %v", texte, attendu)
		}
	}
	m := hierarchie(t)
	m.resolv.locales = false // comme en vrai : la fausse racine, en 127.0.0.2, ne doit rien recevoir
	if _, err := m.demander("www.exemple.test", a); err == nil || len(m.recues()) != 0 {
		t.Errorf("adresse locale interrogée : %v", err)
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

// TestServeurIPv6 : deux domaines dont le serveur n'a qu'une adresse IPv6, donnée avec la délégation ou à chercher.
func TestServeurIPv6(t *testing.T) {
	m := nouveauMonde(t)
	if c, err := net.Listen("tcp", "[::1]:0"); err != nil {
		t.Skip("pas d'IPv6 ici : ", err)
	} else {
		c.Close()
	}
	m.serveur("127.0.0.2", autorite(".", ligne("test", ns, "ns.test"), ligne("ns.test", a, "127.0.0.3")))
	m.serveur("127.0.0.3", autorite("test", ligne("six.test", ns, "ns.six.test"), ligne("ns.six.test", aaaa, "::1"),
		ligne("loin.test", ns, "hote.six.test")))
	m.serveur("[::1]", func(q *message.Message, tcp bool) []*message.Message {
		if q.Questions[0].Nom.Dans(fauxdns.Nom("loin.test")) {
			return autorite("loin.test", ligne("www.loin.test", a, "192.0.2.30"))(q, tcp)
		}
		return autorite("six.test", ligne("www.six.test", a, "192.0.2.10"), ligne("hote.six.test", aaaa, "::1"))(q, tcp)
	})
	for nom, attendu := range map[string]string{"www.six.test": "192.0.2.10", "www.loin.test": "192.0.2.30"} {
		if r, err := m.demander(nom, a); err != nil || len(r.Reponses) != 1 || r.Reponses[0].Valeur() != attendu {
			t.Errorf("%s : %v, %v", nom, r, err)
		}
	}
}

// TestIPv4Dabord : un serveur aux deux adresses n'est jamais interrogé en IPv6 tant que l'IPv4 répond, une machine sans
// IPv6 ne perd pas son budget à essayer, et les adresses IPv6 ne chassent pas les IPv4.
func TestIPv4Dabord(t *testing.T) {
	m := nouveauMonde(t)
	lignes := []message.Enregistrement{ligne("test", ns, "ns.test")}
	for i := range 40 {
		lignes = append(lignes, ligne("ns.test", aaaa, fmt.Sprintf("2001:db8::%d", i+1)))
	}
	m.serveur("127.0.0.2", autorite(".", append(lignes, ligne("ns.test", a, "127.0.0.3"))...)) // l'IPv4 en dernier
	m.serveur("127.0.0.3", autorite("test", ligne("www.test", a, "192.0.2.10")))
	var etapes []string
	m.resolv.suivre = func(s string) { etapes = append(etapes, s) }
	if r, err := m.demander("www.test", a); err != nil || len(r.Reponses) != 1 {
		t.Fatalf("%v, %v", r, err)
	}
	if texte := strings.Join(etapes, "\n"); strings.Contains(texte, "2001:db8") {
		t.Errorf("IPv6 essayée avant l'IPv4 :\n%s", texte)
	}
	z := m.resolv.plusProche(fauxdns.Nom("www.test"))
	if n := len(z.adresses); n != 2*maxServeurs || !slices.Contains(z.adresses, netip.MustParseAddr("127.0.0.3")) {
		t.Errorf("%d adresses retenues : %v", n, z.adresses)
	}

	e := &enquete{r: m.resolv, reste: maxRequetes, sansIPv6: true, introuvables: map[message.Nom]bool{}}
	seule := &zone{nom: fauxdns.Nom("test"), adresses: []netip.Addr{netip.MustParseAddr("2001:db8::1")}}
	if _, _, err := e.interroger(t.Context(), seule, fauxdns.Question("www.test", a), 0); err == nil || e.reste != maxRequetes {
		t.Errorf("sans IPv6 : %v, %d requêtes comptées", err, maxRequetes-e.reste)
	}
	if !sansRoute(fmt.Errorf("x : %w", &net.OpError{Op: "dial", Net: "udp", Err: errors.New("network is unreachable")})) ||
		sansRoute(&net.OpError{Op: "read", Net: "udp", Err: errors.New("connection refused")}) {
		t.Error("absence de route mal reconnue")
	}
}

// TestVoisine : une adresse de mon propre réseau est refusée, même publique.
func TestVoisine(t *testing.T) {
	if !voisine(netip.MustParseAddr("127.0.0.9")) || voisine(netip.MustParseAddr("2606:4700:4700::1111")) {
		t.Error("réseau de la machine mal reconnu")
	}
}
