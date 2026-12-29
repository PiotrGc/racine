// Package resolution trouve une réponse sans aucun résolveur extérieur, en partant des serveurs racine :
//
//	racine : « www.example.org ? Je ne sais pas, demande à ceux de org. »
//	org.   : « demande à ceux de example.org, voici leurs adresses. »
//	example.org. : « www.example.org, c'est 192.0.2.10. »
//
// Ces renvois s'appellent des délégations. Chaque serveur interrogé peut être en panne, mal réglé ou menteur : il n'est
// cru que sur sa zone, et le travail fait pour une question est plafonné. Utilisé par le mode resoudre et -trace.
package resolution

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2" // nosemgrep: go.lang.security.audit.crypto.math_random.math-random-used -- répartit la charge entre les serveurs, ne protège aucun secret
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/PiotrGc/racine/internal/echange"
	"github.com/PiotrGc/racine/internal/message"
)

const (
	maxRequetes   = 60     // envoyées en tout pour UNE question d'un client
	maxCNAME      = 10     // « voir cet autre nom », à la suite
	maxProfondeur = 4      // chercher l'adresse d'un serveur, dont le serveur n'a pas d'adresse non plus…
	maxServeurs   = 13     // retenus par délégation ; la racine et com. en ont 13
	maxSans       = 3      // serveurs sans adresse recherchés par délégation (attaque NXNS, voir adressesDe)
	maxSansTotal  = 10     // et pour toute la question
	maxMinimise   = 10     // questions raccourcies par nom (RFC 9156 § 2.3) ; ensuite, le nom entier
	maxZones      = 20_000 // délégations retenues en mémoire
	dureeZoneMax  = 24 * time.Hour
)

// delais : le temps laissé à chaque serveur. Un premier tour rapide, puis un second plus patient.
var delais = []time.Duration{800 * time.Millisecond, 2 * time.Second}

var (
	errBudget     = errors.New("trop de requêtes pour une seule question")
	errCNAME      = errors.New("trop de CNAME à la suite")
	errProfondeur = errors.New("serveurs dont l'adresse dépend d'autres serveurs, sans fin")
	errServeurs   = errors.New("aucun serveur de la zone ne répond")
	errAutorite   = errors.New("ne fait pas autorité et ne renvoie vers personne")
)

// Racines : les adresses IPv4 des 13 serveurs racine, de a à m (https://www.iana.org/domains/root/servers). Elles ne
// changent presque jamais.
var Racines = []netip.Addr{
	netip.MustParseAddr("198.41.0.4"), netip.MustParseAddr("170.247.170.2"), netip.MustParseAddr("192.33.4.12"),
	netip.MustParseAddr("199.7.91.13"), netip.MustParseAddr("192.203.230.10"), netip.MustParseAddr("192.5.5.241"),
	netip.MustParseAddr("192.112.36.4"), netip.MustParseAddr("198.97.190.53"), netip.MustParseAddr("192.36.148.17"),
	netip.MustParseAddr("192.58.128.30"), netip.MustParseAddr("193.0.14.129"), netip.MustParseAddr("199.7.83.42"),
	netip.MustParseAddr("202.12.27.33"),
}

// zone est une délégation connue : qui interroger pour les noms sous « nom ». Jamais modifiée une fois créée.
// shortcut : IPv4 d'abord, IPv6 quand aucune adresse IPv4 ne répond, et la racine en IPv4 seulement. Une machine sans IPv4
// du tout ne marcherait pas ; ajouter alors les adresses IPv6 à Racines.
type zone struct {
	nom      message.Nom
	adresses []netip.Addr  // données avec la délégation (« glue »)
	sans     []message.Nom // serveurs dont l'adresse reste à chercher
	finit    time.Time
}

// Resolveur est sûr entre plusieurs goroutines.
type Resolveur struct {
	racines []netip.Addr
	port    uint16       // 53, sauf dans les tests
	suivre  func(string) // reçoit une ligne par échange, pour -trace ; nil sinon
	locales bool         // accepte d'interroger des adresses locales : pour les tests seulement

	mu    sync.Mutex
	zones map[message.Nom]*zone
}

// Nouveau crée un résolveur qui part des vrais serveurs racine. suivre peut être nil.
func Nouveau(suivre func(string)) *Resolveur {
	return &Resolveur{racines: Racines, port: 53, suivre: suivre, zones: map[message.Nom]*zone{}}
}

// Resoudre trouve la réponse à une question.
func (r *Resolveur) Resoudre(ctx context.Context, q message.Question) (*message.Message, error) {
	e := &enquete{r: r, reste: maxRequetes, resteSans: maxSansTotal, introuvables: map[message.Nom]bool{}}
	return e.trouver(ctx, q, 0)
}

// enquete est le travail fait pour une question d'un client, avec son budget. Une seule goroutine.
type enquete struct {
	r     *Resolveur
	reste int // requêtes encore permises

	sansIPv6     bool                 // cette machine n'a pas de route IPv6 : inutile d'insister
	resteSans    int                  // recherches d'adresse de serveur encore permises
	introuvables map[message.Nom]bool // serveurs dont l'adresse a déjà été cherchée en vain
}

// trouver cherche un nom, puis suit les CNAME. Chaque nom visé est cherché depuis le début : ce qu'un serveur dit de la
// cible d'un CNAME ne compte pas, il n'a peut-être aucun droit dessus.
func (e *enquete) trouver(ctx context.Context, q message.Question, profondeur int) (*message.Message, error) {
	if profondeur > maxProfondeur {
		return nil, errProfondeur
	}
	var chaine []message.Enregistrement
	for range maxCNAME {
		r, err := e.chercher(ctx, q, profondeur)
		if err != nil {
			return nil, err
		}
		chaine = append(chaine, r.Reponses...)
		if len(r.Reponses) == 0 || r.Reponses[0].Type == q.Type {
			r.Reponses = chaine
			return r, nil
		}
		q.Nom, _ = r.Reponses[0].Cible() // lire ne garde que le type demandé ou un CNAME
	}
	return nil, errCNAME
}

// chercher descend de zone en zone jusqu'à celle qui connaît le nom. La boucle finit toujours : une délégation mène
// forcément à une zone plus profonde, qui contient encore le nom, et le nombre de questions raccourcies est borné.
//
// Minimisation (RFC 9156) : chaque serveur ne voit que l'étiquette de plus dont il a besoin. La racine reçoit « org. »,
// org. reçoit « example.org. », et seul example.org. voit le nom entier.
func (e *enquete) chercher(ctx context.Context, q message.Question, profondeur int) (*message.Message, error) {
	depart := q.Nom
	if q.Type == message.TypeDS {
		depart = depart.Parent() // un DS se demande au-dessus de la coupure
	}
	z := e.r.plusProche(depart)
	visibles := z.nom.Etiquettes() + 1 // nombre d'étiquettes montrées
	for raccourcies := 0; ; raccourcies++ {
		envoi, entier := q, raccourcies >= maxMinimise || visibles >= q.Nom.Etiquettes()
		if !entier {
			envoi = message.Question{Nom: q.Nom.Garder(visibles), Type: message.TypeA, Classe: q.Classe}
		}
		r, sous, err := e.interroger(ctx, z, envoi, profondeur)
		switch {
		case sous != nil:
			z = sous
			e.r.retenir(z)
			visibles = z.nom.Etiquettes() + 1
		case entier && err != nil:
			e.r.oublier(z.nom) // la délégation retenue est peut-être périmée
			return nil, fmt.Errorf("zone %s : %w", z.nom, err)
		case entier:
			return r, nil
		case err == nil && r.Code == message.CodeOK:
			visibles++ // ce nom existe mais n'est pas une zone à part : montrer une étiquette de plus
		case err == nil && z.nom.Etiquettes() < 2:
			return r, nil // la racine ou org. dit que ça n'existe pas : rien n'existe en dessous (RFC 8020)
		default:
			// Des serveurs mal réglés disent « n'existe pas » ou une erreur pour un nom intermédiaire. Le nom entier tranche.
			raccourcies = maxMinimise
		}
	}
}

// interroger pose la question aux serveurs d'une zone, l'un après l'autre, jusqu'à une réponse utilisable : un résultat,
// ou une délégation (sous).
func (e *enquete) interroger(ctx context.Context, z *zone, q message.Question, profondeur int) (r *message.Message, sous *zone, err error) {
	err = errServeurs
	// essayer dit si c'est fini : réponse trouvée, budget épuisé ou temps écoulé.
	essayer := func(adresses []netip.Addr, delai time.Duration) bool {
		for _, a := range adresses {
			if !e.r.locales && !publique(a) || a.Is6() && e.sansIPv6 {
				continue
			}
			if e.reste--; e.reste < 0 {
				err = errBudget
				return true
			}
			if r, sous, err = e.demander(ctx, z, a, q, delai); err == nil || ctx.Err() != nil {
				return true
			}
			e.sansIPv6 = e.sansIPv6 || a.Is6() && sansRoute(err)
		}
		return false
	}
	// Dans un ordre au hasard, pour répartir la charge, mais l'IPv4 d'abord : elle marche partout où racine tourne.
	adresses := slices.Clone(z.adresses)
	rand.Shuffle(len(adresses), func(i, j int) { adresses[i], adresses[j] = adresses[j], adresses[i] })
	slices.SortStableFunc(adresses, func(x, y netip.Addr) int { return x.BitLen() - y.BitLen() })
	if essayer(adresses, delais[0]) {
		return r, sous, err
	}
	if trouvees := e.adressesDe(ctx, z, profondeur); len(trouvees) > 0 {
		if essayer(trouvees, delais[0]) {
			if err == nil && z.nom != message.Racine {
				// Borné comme la glue : sinon la liste grossirait à chaque nouvelle recherche.
				connues := slices.DeleteFunc(slices.Clone(z.adresses), func(a netip.Addr) bool { return slices.Contains(trouvees, a) })
				toutes := append(slices.Clone(trouvees), connues...)
				e.r.retenir(&zone{z.nom, toutes[:min(len(toutes), 2*maxServeurs)], z.sans, z.finit})
			}
			return r, sous, err
		}
		adresses = append(adresses, trouvees...)
	}
	essayer(adresses, delais[1])
	return r, sous, err
}

// sansRoute reconnaît l'échec d'une machine sans IPv6. Ouvrir une socket UDP n'envoie rien : si ça échoue, le problème est
// ici, pas chez le serveur.
func sansRoute(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial" && op.Net == "udp"
}

// nonPubliques : ce que netip.Addr ne sait pas reconnaître seul. En IPv6 : 2001::/23, réservé à des
// protocoles, dont Teredo, et 6to4, qui cachent tous deux une adresse IPv4 (donc peut-être une privée), et les deux blocs
// de documentation.
var nonPubliques = []netip.Prefix{netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("3fff::/20")}

// ipv6Publiques : le seul bloc IPv6 distribué sur Internet. Tout le reste est refusé : local, privé (fc00::/7), ou une
// adresse IPv4 déguisée (::ffff:192.168.1.1, 64:ff9b::/96).
var ipv6Publiques = netip.MustParsePrefix("2000::/3")

// publique dit si une adresse est sur Internet. Une délégation piégée peut donner 192.168.1.1 ou 127.0.0.1 comme
// adresse de serveur : racine enverrait alors des paquets choisis par un inconnu à ma box ou à mes conteneurs.
// En IPv6 il y a un piège de plus : mes appareils ont, chez moi, de vraies adresses publiques, que seule la box protège.
func publique(a netip.Addr) bool {
	if a.Is6() && (!ipv6Publiques.Contains(a) || voisine(a)) {
		return false
	}
	return a.IsGlobalUnicast() && !a.IsPrivate() && !slices.ContainsFunc(nonPubliques, func(p netip.Prefix) bool { return p.Contains(a) })
}

// voisine dit si une adresse est dans un des réseaux de cette machine. Dans le doute, oui.
// shortcut : dans un conteneur, seuls ses propres réseaux sont vus, pas celui de la box ; à revoir si le conteneur reçoit un
// jour une route IPv6.
func voisine(a netip.Addr) bool {
	miennes, err := net.InterfaceAddrs()
	return err != nil || slices.ContainsFunc(miennes, func(m net.Addr) bool {
		reseau, ok := m.(*net.IPNet)
		return ok && reseau.Contains(a.AsSlice())
	})
}

// adressesDe cherche l'adresse des serveurs donnés sans elle. Le premier trouvé suffit, et trois au plus sont cherchés :
// dans l'attaque NXNS, une délégation nomme des dizaines de serveurs inexistants chez une victime, et chaque question
// posée à racine en ferait partir des dizaines vers elle. Un échec est retenu, et le total borné pour toute la question :
// changer de zone ou recommencer ne donne pas droit à de nouveaux essais.
func (e *enquete) adressesDe(ctx context.Context, z *zone, profondeur int) (adresses []netip.Addr) {
	for _, nom := range z.sans[:min(len(z.sans), maxSans)] {
		cle := nom.Cle()
		if e.introuvables[cle] {
			continue
		}
		e.introuvables[cle] = true // tant qu'aucune adresse n'est trouvée
		// AAAA seulement si le serveur existe sans adresse IPv4 : un nom inexistant ne coûte toujours qu'une recherche.
		for _, type_ := range []message.Type{message.TypeA, message.TypeAAAA} {
			if e.resteSans--; e.resteSans < 0 {
				return adresses
			}
			r, err := e.trouver(ctx, message.Question{Nom: nom, Type: type_, Classe: message.ClasseIN}, profondeur+1)
			if err != nil || r.Code != message.CodeOK {
				break
			}
			for _, ligne := range r.Reponses {
				if a, ok := ligne.Adresse(); ok && len(adresses) < 2*maxServeurs && !slices.Contains(adresses, a) {
					adresses = append(adresses, a)
				}
			}
			if len(adresses) > 0 {
				break
			}
		}
		if len(adresses) > 0 {
			delete(e.introuvables, cle)
			break
		}
	}
	return adresses
}

// demander interroge un serveur et lit sa réponse.
func (e *enquete) demander(ctx context.Context, z *zone, a netip.Addr, q message.Question, delai time.Duration) (*message.Message, *zone, error) {
	debut := time.Now()
	essai, annuler := context.WithTimeout(ctx, delai)
	defer annuler()
	recu, err := echange.Demander(essai, netip.AddrPortFrom(a, e.r.port), q, false)
	var r *message.Message
	var sous *zone
	if err == nil {
		r, sous, err = lire(z, q, recu)
	}
	if e.r.suivre != nil {
		e.r.suivre(fmt.Sprintf("%-24s %-15s %s → %s (%d ms)", z.nom, a, q, resume(r, sous, err), time.Since(debut).Milliseconds()))
	}
	return r, sous, err
}

// resume dit en quelques mots ce qu'un serveur a répondu, pour -trace.
func resume(r *message.Message, sous *zone, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded):
		return "pas de réponse"
	case err != nil:
		return err.Error()
	case sous != nil:
		return fmt.Sprintf("voir %s (%d adresses, %d serveurs sans adresse)", sous.nom, len(sous.adresses), len(sous.sans))
	case len(r.Reponses) == 0:
		return r.Code.String() + ", rien pour ce type"
	}
	return fmt.Sprintf("%s %s", r.Reponses[0].Type, r.Reponses[0].Valeur())
}

// lire trie ce qu'un serveur de la zone z a le droit de dire. Trois cas acceptés :
//   - il fait autorité et donne l'enregistrement demandé, ou un CNAME ;
//   - il fait autorité et dit que le nom, ou ce type, n'existe pas ;
//   - il renvoie vers une zone plus profonde.
//
// Tout le reste est jeté : autres noms, zones voisines, réponses sans autorité.
func lire(z *zone, q message.Question, m *message.Message) (*message.Message, *zone, error) {
	if m.Code != message.CodeOK && m.Code != message.CodeInconnu {
		return nil, nil, fmt.Errorf("répond %s", m.Code)
	}
	var voulus, cname []message.Enregistrement
	for _, e := range m.Reponses {
		switch {
		case e.Classe != message.ClasseIN || !e.Nom.Egal(q.Nom):
		case e.Type == q.Type:
			voulus = append(voulus, e)
		case e.Type == message.TypeCNAME && cname == nil:
			cname = []message.Enregistrement{e}
		}
	}
	if voulus == nil {
		voulus = cname
	}
	switch {
	case m.Autorite && voulus != nil:
		return &message.Message{Reponses: voulus}, nil, nil
	case m.Code == message.CodeOK && voulus == nil:
		if sous := delegation(z, q, m); sous != nil {
			return nil, sous, nil
		}
	}
	if !m.Autorite {
		return nil, nil, errAutorite
	}
	// Réponse négative : la fiche SOA dit combien de temps la garder, si elle vient bien d'une zone de ce serveur.
	negative := &message.Message{Code: m.Code}
	for _, e := range m.Autorites {
		if e.Type == message.TypeSOA && e.Classe == message.ClasseIN && e.Nom.Dans(z.nom) && q.Nom.Dans(e.Nom) {
			negative.Autorites = []message.Enregistrement{e}
			break
		}
	}
	return negative, nil, nil
}

// delegation lit un renvoi : des NS dans la section autorité, et des adresses (« glue ») dans les additionnels. Refusé
// s'il ne descend pas : vers la même zone, une zone au-dessus, ou une branche où le nom cherché n'est pas.
func delegation(z *zone, q message.Question, m *message.Message) *zone {
	var sous *zone
	var serveurs []message.Nom
	for _, e := range m.Autorites {
		if e.Type != message.TypeNS || e.Classe != message.ClasseIN || !e.Nom.Dans(z.nom) || e.Nom.Egal(z.nom) || !q.Nom.Dans(e.Nom) {
			continue
		}
		if sous == nil {
			sous = &zone{nom: e.Nom.Cle(), finit: time.Now().Add(dureeZoneMax)}
		}
		if !e.Nom.Egal(sous.nom) || len(serveurs) == maxServeurs {
			continue
		}
		if fin := time.Now().Add(time.Duration(e.TTL) * time.Second); fin.Before(sous.finit) {
			sous.finit = fin
		}
		cible, _ := e.Cible()
		serveurs = append(serveurs, cible)
	}
	if sous == nil {
		return nil
	}
	var ipv6 []netip.Addr // à part : elles ne doivent pas prendre la place des IPv4
	for _, serveur := range serveurs {
		trouve := false
		for _, e := range m.Additionnels {
			// Une adresse hors de la zone du serveur interrogé n'est pas crue : org. n'a rien à dire sur ns.exemple.com.
			a, ok := e.Adresse()
			if !ok || e.Classe != message.ClasseIN || !e.Nom.Egal(serveur) || !serveur.Dans(z.nom) {
				continue
			}
			if e.Type == message.TypeAAAA {
				ipv6 = append(ipv6, a)
			} else if len(sous.adresses) < 2*maxServeurs {
				sous.adresses = append(sous.adresses, a)
				trouve = true
			}
		}
		// Sans adresse IPv4, un serveur est recherché même s'il en a une IPv6 : cette machine n'a peut-être pas d'IPv6.
		// Mais un serveur rangé DANS la zone qu'il sert est introuvable : il faudrait déjà la connaître.
		if !trouve && !serveur.Dans(sous.nom) {
			sous.sans = append(sous.sans, serveur)
		}
	}
	sous.adresses = append(sous.adresses, ipv6[:min(len(ipv6), 2*maxServeurs-len(sous.adresses))]...)
	return sous
}

// plusProche rend la zone retenue la plus profonde qui contient ce nom, ou la racine.
func (r *Resolveur) plusProche(n message.Nom) *zone {
	r.mu.Lock()
	defer r.mu.Unlock()
	for n = n.Cle(); n != message.Racine; n = n.Parent() {
		if z, ok := r.zones[n]; ok {
			if time.Now().Before(z.finit) {
				return z
			}
			delete(r.zones, n)
		}
	}
	return &zone{nom: message.Racine, adresses: r.racines}
}

// retenir garde une délégation. Plein, il en oublie une au hasard (l'ordre de parcours d'une map de Go l'est).
func (r *Resolveur) retenir(z *zone) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.zones) >= maxZones {
		for nom := range r.zones {
			delete(r.zones, nom)
			break
		}
	}
	r.zones[z.nom] = z
}

func (r *Resolveur) oublier(nom message.Nom) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.zones, nom)
}
