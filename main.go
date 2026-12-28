// racine : un résolveur DNS filtrant, écrit à la main pour comprendre ce qui se passe entre un nom et une adresse.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/PiotrGc/racine/internal/blocage"
	"github.com/PiotrGc/racine/internal/cache"
	"github.com/PiotrGc/racine/internal/message"
	"github.com/PiotrGc/racine/internal/resolution"
	"github.com/PiotrGc/racine/internal/serveur"
)

// version est affichée par « racine -version ». Elle suit les versions du plan (V0.1 → 0.1.0).
const version = "0.10.0"

// options : tout ce qui se choisit sur la ligne de commande.
type options struct {
	version, reseauPrive bool
	lire, ecouter, amont string
	mode, trace, type_   string
	bloquer, autoriser   string
	metriques, journal   string
	cacheMo, journalMo   int
	journalJours         int
}

func main() {
	var o options
	flag.BoolVar(&o.version, "version", false, "affiche la version et quitte")
	flag.StringVar(&o.lire, "lire", "", "affiche en clair un message DNS enregistré dans un `fichier`")
	flag.StringVar(&o.ecouter, "ecouter", "", "répond aux questions sur cette `adresse`, en UDP et en TCP (127.0.0.1:5300)")
	flag.BoolVar(&o.reseauPrive, "reseau-prive", false, "accepte d'écouter sur une IP privée, pour un conteneur (jamais partout)")
	flag.StringVar(&o.amont, "amont", "", "`adresse` du résolveur à qui transmettre les questions (1.1.1.1:53)")
	flag.IntVar(&o.cacheMo, "cache", 32, "taille du cache, en `Mo`")
	flag.StringVar(&o.bloquer, "bloquer", "", "`fichier` des domaines refusés, un par ligne ; rechargé dès qu'il change")
	flag.StringVar(&o.autoriser, "autoriser", "", "`fichier` des exceptions, prioritaires sur -bloquer")
	flag.StringVar(&o.mode, "mode", "transmettre", "transmettre (à -amont) ou resoudre (depuis les serveurs racine)")
	flag.StringVar(&o.trace, "trace", "", "cherche ce `nom` depuis la racine, en affichant chaque étape")
	flag.StringVar(&o.type_, "type", "A", "`type` demandé par -trace (A, AAAA, MX, TXT, NS…)")
	flag.StringVar(&o.metriques, "metriques", "", "sert la page /metrics de Prometheus sur cette `adresse` (127.0.0.1:9153)")
	flag.StringVar(&o.journal, "journal", "", "`fichier` où écrire une ligne JSON par question")
	flag.IntVar(&o.journalMo, "journal-mo", 10, "taille en `Mo` à partir de laquelle le journal est renommé en « .1 »")
	flag.IntVar(&o.journalJours, "journal-jours", 7, "`jours` au bout desquels une ligne du journal est effacée")
	flag.Parse()
	switch {
	case flag.NArg() > 0:
		quitter(2, fmt.Errorf("argument en trop : %q", flag.Arg(0)))
	case o.version:
		fmt.Println("racine", version)
	case o.lire != "":
		if err := lireFichier(os.Stdout, o.lire); err != nil {
			quitter(1, err)
		}
	case o.trace != "":
		if err := tracer(os.Stdout, o.trace, o.type_); err != nil {
			quitter(1, err)
		}
	case o.ecouter != "":
		// Ctrl+C, ou « docker stop » (SIGTERM) : finir les réponses en cours, puis s'arrêter.
		ctx, arreter := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer arreter()
		if code, err := servir(ctx, o); err != nil {
			quitter(code, err)
		}
	default:
		quitter(2, errors.New("rien à faire ; essayer -ecouter 127.0.0.1:5300 -amont 1.1.1.1:53, ou -help"))
	}
}

// servir vérifie les options, ouvre les ports et répond jusqu'à l'arrêt. Rend aussi le code de sortie d'une erreur.
func servir(ctx context.Context, o options) (int, error) {
	if err := serveur.VerifierAdresse(o.ecouter, o.reseauPrive); err != nil {
		return 2, err
	}
	var chercher amont
	origine := "part de la racine"
	switch {
	case o.mode == "transmettre":
		resolveur, err := netip.ParseAddrPort(o.amont)
		if err != nil {
			return 2, fmt.Errorf("-amont %q : attendu une IP et un port (1.1.1.1:53)", o.amont)
		}
		chercher, origine = transmettre(resolveur), "transmet à "+o.amont
	case o.mode != "resoudre":
		return 2, fmt.Errorf("-mode %q : attendu transmettre ou resoudre", o.mode)
	case o.amont != "":
		return 2, errors.New("-amont ne sert pas avec -mode resoudre")
	default:
		chercher = resolution.Nouveau(nil).Resoudre
	}
	if o.cacheMo < 1 || o.cacheMo > 4096 {
		return 2, fmt.Errorf("-cache %d : attendu de 1 à 4096 Mo", o.cacheMo)
	}
	s := &service{amont: chercher, compteurs: nouveauxCompteurs(), cache: cache.Nouveau(o.cacheMo<<20, time.Now)}
	switch {
	case o.bloquer != "":
		liste, err := blocage.Charger(o.bloquer, o.autoriser)
		if err != nil {
			return 1, err
		}
		s.liste = liste
		noter(fmt.Sprintf("%d domaines bloqués", s.liste.Taille()))
		go s.liste.Surveiller(ctx, 10*time.Second, func(phrase string, reussi bool) {
			s.compteurs.recharge(reussi)
			noter(phrase)
		})
	case o.autoriser != "":
		return 2, errors.New("-autoriser ne sert qu'avec -bloquer")
	}
	if o.journal != "" {
		if o.journalMo < 1 || o.journalMo > 1024 {
			return 2, fmt.Errorf("-journal-mo %d : attendu de 1 à 1024 Mo", o.journalMo)
		}
		if o.journalJours < 1 || o.journalJours > 365 {
			return 2, fmt.Errorf("-journal-jours %d : attendu de 1 à 365", o.journalJours)
		}
		j, err := ouvrirJournal(o.journal, int64(o.journalMo)<<20)
		if err != nil {
			return 1, err
		}
		s.journal = j
		go j.surveiller(ctx, time.Duration(o.journalJours)*24*time.Hour)
	}
	if o.metriques != "" {
		if err := serveur.VerifierAdresse(o.metriques, o.reseauPrive); err != nil {
			return 2, fmt.Errorf("-metriques : %w", err)
		}
		ecoute, err := net.Listen("tcp", o.metriques)
		if err != nil {
			return 1, err
		}
		page := serveurMetriques(s)
		defer page.Close()
		go page.Serve(ecoute) // finit avec Close
	}
	srv, err := serveur.Ouvrir(o.ecouter, s.repondre)
	if err != nil {
		return 1, err
	}
	noter(fmt.Sprintf("version %s, écoute sur %s, %s", version, srv.Adresse(), origine))
	return 1, srv.Servir(ctx)
}

// tracer cherche un nom depuis la racine et affiche chaque serveur interrogé, puis la réponse.
func tracer(sortie io.Writer, nom, type_ string) error {
	n, err := message.NomDepuisTexte(nom)
	if err != nil {
		return fmt.Errorf("-trace %q : %w", nom, err)
	}
	t, err := message.TypeDepuisTexte(type_)
	if err != nil {
		return err
	}
	fmt.Fprintf(sortie, "%-24s %-15s question → réponse\n", "zone", "serveur")
	ctx, annuler := context.WithTimeout(context.Background(), 20*time.Second)
	defer annuler()
	suivre := func(etape string) { fmt.Fprintln(sortie, etape) }
	r, err := resolution.Nouveau(suivre).Resoudre(ctx, message.Question{Nom: n, Type: t, Classe: message.ClasseIN})
	if err != nil {
		return err
	}
	fmt.Fprintf(sortie, "\n%s\n", r.Code)
	for _, e := range r.Reponses {
		fmt.Fprintln(sortie, e)
	}
	return nil
}

// lireFichier affiche un message DNS. Un message fait 65 535 octets au plus : la suite d'un fichier plus gros n'est pas
// lue, et rend le message invalide.
func lireFichier(sortie io.Writer, chemin string) error {
	f, err := os.Open(chemin)
	if err != nil {
		return err
	}
	defer f.Close()
	paquet, err := io.ReadAll(io.LimitReader(f, 65536))
	if err != nil {
		return err
	}
	m, err := message.Lire(paquet)
	if err != nil {
		return fmt.Errorf("%s : %w", chemin, err)
	}
	fmt.Fprint(sortie, m)
	return nil
}

// noter écrit une ligne sur la vie de racine (démarrage, liste rechargée). Jamais un nom demandé.
func noter(phrase string) { fmt.Fprintln(os.Stderr, "racine :", phrase) }

// quitter écrit l'erreur et arrête racine avec ce code (2 : mauvaises options, 1 : le reste).
func quitter(code int, err error) {
	fmt.Fprintln(os.Stderr, "racine :", err)
	os.Exit(code)
}
