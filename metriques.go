// La page /metrics de racine, au format texte de Prometheus, écrite à la main comme dans sonde. Aucune étiquette ne vient
// d'une question : ni nom, ni adresse. La page ne dévoile pas ma navigation, et personne ne peut créer des séries sans
// fin dans Prometheus.
//
// Le format (version 0.0.4) : https://prometheus.io/docs/instrumenting/exposition_formats/
package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// resultat dit d'où vient une réponse. Le même mot sert dans le journal et dans /metrics.
type resultat string

const (
	duCache  resultat = "cache"    // déjà connue, ou partagée avec une demande identique en cours
	resolue  resultat = "resolue"  // cherchée dehors
	bloquee  resultat = "bloquee"  // dans la liste, ou un CNAME y mène
	reservee resultat = "reservee" // nom local, jamais envoyé dehors
	enEchec  resultat = "echec"    // SERVFAIL, REFUSED… : pas de réponse utilisable
)

var resultats = []resultat{duCache, resolue, bloquee, reservee, enEchec}

// bornes des durées, en secondes : d'un résolveur voisin (5 ms) à l'abandon (12 s).
var bornes = [...]float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}

// compteurs : ce que racine a fait depuis son démarrage.
type compteurs struct {
	mu        sync.Mutex
	questions map[resultat]int
	paniers   [len(bornes) + 1]int // le dernier : plus de 10 s
	somme     float64
	recharges map[bool]int // listes rechargées (true) ou refusées (false)
}

func nouveauxCompteurs() *compteurs {
	return &compteurs{questions: map[resultat]int{}, recharges: map[bool]int{}}
}

// question compte une question. Seules les recherches dehors entrent dans les durées : le cache répond en moins d'une
// milliseconde, et cacherait un résolveur lent dans la moyenne.
func (c *compteurs) question(r resultat, duree time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.questions[r]++
	if r != resolue {
		return
	}
	panier := 0
	for panier < len(bornes) && duree.Seconds() > bornes[panier] {
		panier++
	}
	c.paniers[panier]++
	c.somme += duree.Seconds()
}

// recharge compte un rechargement de la liste de blocage.
func (c *compteurs) recharge(reussi bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recharges[reussi]++
}

// serveurMetriques rend le serveur de la page. Délais courts et en-têtes bornés : un client lent ne garde rien.
func serveurMetriques(s *service) *http.Server {
	routes := http.NewServeMux()
	routes.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		var page bytes.Buffer // préparée en mémoire : un client lent ne retient pas le verrou
		s.ecrireMetriques(&page)
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Write(page.Bytes()) // nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter -- du texte brut (text/plain), sans rien qui vienne d'une question
	})
	return &http.Server{Handler: routes, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second,
		IdleTimeout: time.Minute, MaxHeaderBytes: 8 << 10}
}

// ecrireMetriques écrit la page. Toutes les séries existent dès le départ, à 0 : Prometheus mesure une hausse, et un
// compteur qui apparaîtrait directement à 1 n'en montrerait aucune.
func (s *service) ecrireMetriques(w io.Writer) {
	c := s.compteurs
	c.mu.Lock()
	defer c.mu.Unlock()
	entete := func(nom, sorte, aide string) { fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", nom, aide, nom, sorte) }

	entete("racine_info", "gauge", "La version de racine, toujours à 1.")
	fmt.Fprintf(w, "racine_info{version=%q} 1\n", version)

	entete("racine_questions_total", "counter", "Questions reçues, par résultat.")
	for _, r := range resultats {
		fmt.Fprintf(w, "racine_questions_total{resultat=%q} %d\n", string(r), c.questions[r])
	}

	entete("racine_recherche_seconds", "histogram", "Durée des recherches dehors (resultat=resolue).")
	cumul := 0
	for i, borne := range bornes {
		cumul += c.paniers[i]
		fmt.Fprintf(w, "racine_recherche_seconds_bucket{le=\"%g\"} %d\n", borne, cumul)
	}
	cumul += c.paniers[len(bornes)]
	fmt.Fprintf(w, "racine_recherche_seconds_bucket{le=\"+Inf\"} %d\n", cumul)
	fmt.Fprintf(w, "racine_recherche_seconds_sum %g\nracine_recherche_seconds_count %d\n", c.somme, cumul)

	entrees, octets := s.cache.Etat()
	entete("racine_cache_entrees", "gauge", "Réponses gardées dans le cache.")
	fmt.Fprintf(w, "racine_cache_entrees %d\n", entrees)
	entete("racine_cache_octets", "gauge", "Taille estimée du cache.")
	fmt.Fprintf(w, "racine_cache_octets %d\n", octets)

	domaines := 0
	if s.liste != nil {
		domaines = s.liste.Taille()
	}
	entete("racine_liste_domaines", "gauge", "Domaines de la liste de blocage.")
	fmt.Fprintf(w, "racine_liste_domaines %d\n", domaines)
	entete("racine_liste_rechargements_total", "counter", "Listes rechargées, ou refusées (l'ancienne reste).")
	fmt.Fprintf(w, "racine_liste_rechargements_total{resultat=\"reussi\"} %d\n", c.recharges[true])
	fmt.Fprintf(w, "racine_liste_rechargements_total{resultat=\"refuse\"} %d\n", c.recharges[false])

	var perdues int64
	if s.journal != nil {
		perdues = s.journal.perdues.Load()
	}
	entete("racine_journal_lignes_perdues_total", "counter", "Lignes du journal pas écrites (disque plein, par exemple).")
	fmt.Fprintf(w, "racine_journal_lignes_perdues_total %d\n", perdues)
}
