// Package serveur reçoit les questions des clients en UDP et en TCP, les vérifie, et envoie les réponses. Il ne sait
// pas trouver une réponse : il la demande à la fonction Repondre, donnée par main.go.
//
// Rien n'est sans limite : questions traitées en même temps, connexions TCP ouvertes, temps laissé à un client lent.
package serveur

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"

	"github.com/PiotrGc/racine/internal/echange"
	"github.com/PiotrGc/racine/internal/message"
)

const (
	maxEnCours   = 2048             // questions UDP traitées en même temps ; plus que cache.maxRecherches, exprès
	maxTCP       = 64               // connexions TCP ouvertes en même temps
	attenteTCP   = 10 * time.Second // pour recevoir une question entière, ou accepter une réponse
	dureeMaximum = 12 * time.Second // pour répondre à une question, quoi qu'il arrive
)

// Repondre trouve la réponse à une question. Elle rend toujours un message : une panne devient un SERVFAIL. Seuls
// son code et ses enregistrements servent : le serveur remet lui-même l'identifiant, la question et les drapeaux.
type Repondre func(ctx context.Context, client netip.Addr, q message.Question) *message.Message

// VerifierAdresse refuse d'écouter partout : un résolveur ouvert à Internet sert à amplifier des attaques contre
// d'autres. Sans l'option -reseau-prive, seule la machine elle-même est acceptée ; avec, une IP privée aussi.
func VerifierAdresse(adresse string, reseauPrive bool) error {
	a, err := netip.ParseAddrPort(adresse)
	if err != nil {
		return fmt.Errorf("adresse %q : attendu une IP et un port (127.0.0.1:5300)", adresse)
	}
	if ip := a.Addr().Unmap(); ip.IsLoopback() || reseauPrive && ip.IsPrivate() {
		return nil
	}
	return fmt.Errorf("adresse %q refusée : racine n'écoute que sur 127.0.0.1, ou sur une IP privée avec -reseau-prive", adresse)
}

// Serveur garde les deux sockets, ouvertes sur la même adresse.
type Serveur struct {
	udp      *net.UDPConn
	tcp      *net.TCPListener
	repondre Repondre
}

// Ouvrir écoute en UDP et en TCP. L'adresse est vérifiée avant, par VerifierAdresse. Avec le port 0 (tests), le noyau en
// choisit un, le même pour les deux.
func Ouvrir(adresse string, repondre Repondre) (*Serveur, error) {
	a, err := netip.ParseAddrPort(adresse)
	if err != nil {
		return nil, err
	}
	tcp, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(a))
	if err != nil {
		return nil, err
	}
	udp, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(tcp.Addr().(*net.TCPAddr).AddrPort()))
	if err != nil {
		tcp.Close()
		if a.Port() == 0 && errors.Is(err, syscall.EADDRINUSE) {
			return Ouvrir(adresse, repondre) // le port choisi en TCP était pris en UDP : en demander un autre
		}
		return nil, err
	}
	return &Serveur{udp, tcp, repondre}, nil
}

// Adresse rend l'adresse d'écoute réelle.
func (s *Serveur) Adresse() netip.AddrPort { return s.tcp.Addr().(*net.TCPAddr).AddrPort() }

// Servir répond aux clients jusqu'à la fin du contexte, puis attend les réponses en cours. Rend nil sur un arrêt demandé.
func (s *Serveur) Servir(ctx context.Context) error {
	ctx, annuler := context.WithCancelCause(ctx)
	defer annuler(nil)
	// La fermeture des sockets est ce qui réveille les deux boucles, bloquées en lecture.
	context.AfterFunc(ctx, func() { s.udp.Close(); s.tcp.Close() })
	var boucles sync.WaitGroup
	boucles.Go(func() { annuler(s.boucleUDP(ctx)) })
	boucles.Go(func() { annuler(s.boucleTCP(ctx)) })
	boucles.Wait()
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) && !errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
}

func (s *Serveur) boucleUDP(ctx context.Context) error {
	var enCours sync.WaitGroup
	defer enCours.Wait()
	places := make(chan struct{}, maxEnCours)
	tampon := make([]byte, 65535)
	for {
		n, client, err := s.udp.ReadFromUDPAddrPort(tampon)
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				time.Sleep(50 * time.Millisecond) // erreur passagère du noyau : continuer, sans tourner à vide
				continue
			}
			return err
		}
		q, err := message.Lire(tampon[:n])
		if n < 12 || err == nil && q.Reponse {
			continue // une réponse reçue ici n'attend rien : y répondre ferait boucler deux serveurs entre eux
		}
		if err != nil {
			if tampon[2]&0x80 == 0 {
				s.udp.WriteToUDPAddrPort(illisible(tampon[:n]), client)
			}
			continue
		}
		places <- struct{}{}
		enCours.Go(func() {
			defer func() { <-places }()
			taille, _ := q.EDNS()
			// Le client peut accepter plus que 1232 octets, mais un gros paquet serait coupé en morceaux.
			if paquet := ecrire(s.traiter(ctx, client.Addr(), q), min(taille, message.TailleUDP)); paquet != nil {
				s.udp.WriteToUDPAddrPort(paquet, client)
			}
		})
	}
}

func (s *Serveur) boucleTCP(ctx context.Context) error {
	var ouvertes sync.WaitGroup
	defer ouvertes.Wait()
	places := make(chan struct{}, maxTCP)
	for {
		c, err := s.tcp.AcceptTCP()
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				time.Sleep(50 * time.Millisecond) // plus de descripteur libre, par exemple : ne pas tourner à vide
				continue
			}
			return err
		}
		select {
		case places <- struct{}{}:
			ouvertes.Go(func() {
				defer func() { <-places }()
				s.servirTCP(ctx, c)
			})
		default:
			c.Close() // complet : mieux vaut un refus net qu'une attente
		}
	}
}

// servirTCP répond aux questions d'une connexion, l'une après l'autre (RFC 7766 § 6.2.1).
func (s *Serveur) servirTCP(ctx context.Context, c *net.TCPConn) {
	defer c.Close()
	defer context.AfterFunc(ctx, func() { c.Close() })()
	client := c.RemoteAddr().(*net.TCPAddr).AddrPort().Addr()
	for {
		// Une seule échéance pour toute la question : un octet de temps en temps ne la repousse pas.
		c.SetDeadline(time.Now().Add(attenteTCP))
		paquet, err := echange.LireTCP(c)
		if err != nil {
			return
		}
		q, err := message.Lire(paquet)
		if err != nil || q.Reponse {
			return
		}
		reponse := ecrire(s.traiter(ctx, client, q), 65535)
		c.SetDeadline(time.Now().Add(attenteTCP))
		if reponse == nil || echange.EcrireTCP(c, reponse) != nil {
			return
		}
	}
}

// illisible rend un FORMERR : l'en-tête seul, avec l'identifiant du client.
func illisible(paquet []byte) []byte {
	return []byte{paquet[0], paquet[1], 0x80, byte(message.CodeFormat), 0, 0, 0, 0, 0, 0, 0, 0}
}

// traiter vérifie la question, la fait résoudre et prépare la réponse complète.
func (s *Serveur) traiter(ctx context.Context, client netip.Addr, q *message.Message) *message.Message {
	r := &message.Message{ID: q.ID, Reponse: true, Operation: q.Operation, Recursion: q.Recursion, RecursionOK: true,
		SansVerif: q.SansVerif}
	if len(q.Questions) == 1 { // sinon rien n'est recopié : mille questions feraient une réponse géante
		r.Questions = q.Questions
	}
	if _, ok := q.EDNS(); ok {
		r.AjouterEDNS()
	}
	switch {
	case q.Operation != 0:
		r.Code = message.CodePasPrevu
	case len(q.Questions) != 1:
		r.Code = message.CodeFormat
	case q.Questions[0].Classe != message.ClasseIN, refuse(q.Questions[0].Type):
		r.Code = message.CodeRefuse
	default:
		ctx, annuler := context.WithTimeout(ctx, dureeMaximum)
		defer annuler()
		trouve := s.repondre(ctx, client, q.Questions[0])
		r.Code, r.Reponses, r.Autorites = trouve.Code, trouve.Reponses, trouve.Autorites
	}
	return r
}

// refuse : ANY demande tout ce qu'un nom possède (la réponse géante des attaques par amplification, RFC 8482), AXFR et
// IXFR une zone entière, OPT n'est pas un vrai type.
func refuse(t message.Type) bool {
	return t == message.TypeANY || t == message.TypeAXFR || t == message.TypeIXFR || t == message.TypeOPT
}

// ecrire encode la réponse. Trop longue pour l'UDP du client, elle part vide avec le drapeau « coupée » : le client
// redemande en TCP.
func ecrire(r *message.Message, maximum int) []byte {
	paquet, err := r.Ecrire()
	if err == nil && len(paquet) <= maximum {
		return paquet
	}
	if maximum == 65535 {
		r.Code = message.CodeEchec // même TCP ne peut pas la porter
	} else {
		r.Coupe = true
	}
	r.Reponses, r.Autorites = nil, nil
	paquet, err = r.Ecrire()
	if err != nil {
		return nil
	}
	return paquet
}
