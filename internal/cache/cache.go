// Package cache garde les réponses déjà trouvées, le temps que leur durée de vie (TTL) l'autorise. La deuxième demande
// du même nom ne sort plus du PC. Utilisé par service.go.
//
//   - Mémoire bornée en octets : quand elle est pleine, la réponse utilisée il y a le plus longtemps part (LRU).
//   - « Ce nom n'existe pas » se garde aussi (RFC 2308), et un échec quelques secondes (RFC 9520) : un domaine en panne
//     redemandé en boucle ne fait pas partir une rafale de requêtes.
//   - Vingt demandes identiques au même moment n'en font qu'une.
package cache

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/PiotrGc/racine/internal/message"
)

const (
	dureeMax         = 24 * time.Hour  // un TTL plus long est ramené à un jour
	dureeNegativeMax = time.Hour       // un « n'existe pas » (RFC 2308 § 5 conseille 1 à 3 heures au plus)
	dureeEchec       = 5 * time.Second // un SERVFAIL (RFC 9520 § 3.2 : de 1 seconde à 5 minutes)
	coutFixe         = 200             // estimation, en octets, de ce que Go ajoute autour d'une entrée
	dureeRecherche   = 12 * time.Second
	maxRecherches    = 512 // en même temps ; au-delà, échec immédiat (voir Obtenir)
)

// errPlein n'est pas gardée dans le cache : le nom a droit à un nouvel essai tout de suite.
var errPlein = errors.New("trop de recherches en cours")

// Chercher trouve une réponse quand le cache ne l'a pas.
type Chercher func(ctx context.Context, q message.Question) (*message.Message, error)

// cle : les majuscules ne comptent pas. La classe est toujours IN.
type cle struct {
	nom   message.Nom
	type_ message.Type
}

type entree struct {
	cle           cle
	reponse       *message.Message
	gardee, finit time.Time
	taille        int
}

// recherche est une demande en cours, partagée par tous ceux qui posent la même question.
type recherche struct {
	finie   chan struct{} // fermé quand reponse et err sont prêts
	reponse *message.Message
	err     error
}

// Cache est sûr entre plusieurs goroutines.
type Cache struct {
	mu        sync.Mutex
	entrees   map[cle]*list.Element
	ordre     *list.List // la plus récemment utilisée en tête
	enCours   map[cle]*recherche
	octets    int
	maxOctets int
	horloge   func() time.Time
}

// Nouveau crée un cache d'au plus maxOctets. L'horloge est time.Now, sauf dans les tests.
func Nouveau(maxOctets int, horloge func() time.Time) *Cache {
	return &Cache{entrees: map[cle]*list.Element{}, ordre: list.New(), enCours: map[cle]*recherche{}, maxOctets: maxOctets, horloge: horloge}
}

// Obtenir rend la réponse gardée, ou la cherche et la garde. duCache dit si rien n'est sorti pour cette demande.
//
// Pendant une panne de réseau, chaque recherche dure jusqu'à dureeRecherche et elles s'accumulent. Les refuser au-delà de
// maxRecherches laisse passer ce qui n'a pas besoin du réseau : le cache, les domaines bloqués, les noms locaux.
func (c *Cache) Obtenir(ctx context.Context, q message.Question, chercher Chercher) (r *message.Message, duCache bool, err error) {
	k := cle{q.Nom.Cle(), q.Type}
	c.mu.Lock()
	if r := c.lire(k); r != nil {
		c.mu.Unlock()
		return r, true, nil
	}
	enCours, dejaLancee := c.enCours[k]
	if !dejaLancee {
		if len(c.enCours) >= maxRecherches {
			c.mu.Unlock()
			return nil, false, errPlein
		}
		enCours = &recherche{finie: make(chan struct{})}
		c.enCours[k] = enCours
		// La recherche ne dépend pas du premier client : s'il s'en va, les autres attendent toujours la réponse.
		go c.chercher(context.WithoutCancel(ctx), k, q, enCours, chercher)
	}
	c.mu.Unlock()
	select {
	case <-enCours.finie:
		return enCours.reponse, dejaLancee, enCours.err
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}

func (c *Cache) chercher(ctx context.Context, k cle, q message.Question, e *recherche, chercher Chercher) {
	ctx, annuler := context.WithTimeout(ctx, dureeRecherche)
	defer annuler()
	e.reponse, e.err = chercher(ctx, q)
	c.mu.Lock()
	defer c.mu.Unlock()
	if e.err != nil {
		c.garder(k, &message.Message{Code: message.CodeEchec})
	} else {
		c.garder(k, e.reponse)
	}
	delete(c.enCours, k)
	close(e.finie)
}

// lire rend une copie de la réponse, ses TTL diminués du temps passé ici, ou nil. À appeler avec le verrou.
func (c *Cache) lire(k cle) *message.Message {
	element, ok := c.entrees[k]
	if !ok {
		return nil
	}
	e := element.Value.(*entree)
	maintenant := c.horloge()
	if !maintenant.Before(e.finit) {
		c.oublier(element)
		return nil
	}
	c.ordre.MoveToFront(element)
	passe := uint32(maintenant.Sub(e.gardee) / time.Second)
	r := *e.reponse
	r.Reponses, r.Autorites = vieillir(r.Reponses, passe), vieillir(r.Autorites, passe)
	return &r
}

// vieillir copie des enregistrements en décomptant le temps passé. Les données, jamais modifiées, sont partagées.
func vieillir(section []message.Enregistrement, passe uint32) []message.Enregistrement {
	copie := make([]message.Enregistrement, len(section))
	for i, e := range section {
		e.TTL -= min(passe, e.TTL)
		copie[i] = e
	}
	return copie
}

// garder range une réponse, puis fait de la place. À appeler avec le verrou.
func (c *Cache) garder(k cle, r *message.Message) {
	duree := duree(r)
	if duree <= 0 {
		return
	}
	taille := coutFixe + 2*len(k.nom)
	for _, section := range [][]message.Enregistrement{r.Reponses, r.Autorites} {
		for _, e := range section {
			taille += 64 + len(e.Nom) + len(e.Donnees)
		}
	}
	if ancien, ok := c.entrees[k]; ok {
		c.oublier(ancien)
	}
	maintenant := c.horloge()
	// Les additionnels ne sont pas gardés : le client ne les reçoit pas.
	copie := &message.Message{Code: r.Code, Reponses: r.Reponses, Autorites: r.Autorites}
	c.entrees[k] = c.ordre.PushFront(&entree{k, copie, maintenant, maintenant.Add(duree), taille})
	c.octets += taille
	for c.octets > c.maxOctets {
		c.oublier(c.ordre.Back())
	}
}

func (c *Cache) oublier(element *list.Element) {
	e := c.ordre.Remove(element).(*entree)
	delete(c.entrees, e.cle)
	c.octets -= e.taille
}

// duree dit combien de temps garder une réponse. 0 : ne pas la garder.
func duree(r *message.Message) time.Duration {
	switch {
	case r.Code != message.CodeOK && r.Code != message.CodeInconnu:
		return dureeEchec
	case r.Code == message.CodeOK && len(r.Reponses) > 0:
		d := dureeMax
		for _, e := range r.Reponses {
			d = min(d, time.Duration(e.TTL)*time.Second) // la chaîne vaut ce que vaut son maillon le plus court
		}
		return d
	}
	// Réponse négative : le plus petit du TTL du SOA et de son minimum (RFC 2308 § 5). Sans SOA, elle ne se garde pas.
	for _, e := range r.Autorites {
		if minimum, ok := e.MinimumSOA(); ok {
			d := min(time.Duration(min(minimum, e.TTL))*time.Second, dureeNegativeMax)
			for _, cname := range r.Reponses {
				d = min(d, time.Duration(cname.TTL)*time.Second)
			}
			return d
		}
	}
	return 0
}

// Etat rend le nombre de réponses gardées et leur taille estimée, pour /metrics.
func (c *Cache) Etat() (entrees, octets int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entrees), c.octets
}
