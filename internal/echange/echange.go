// Package echange envoie une question à un serveur DNS et attend sa réponse. C'est ici que se jouent les défenses de la
// RFC 5452 contre les fausses réponses : pour en faire accepter une, il faut deviner à la fois
//   - le port source : une socket neuve par question, dont le noyau choisit le port au hasard ;
//   - l'identifiant : 16 bits tirés par crypto/rand ;
//   - la question posée ;
//
// et arriver avant la vraie, depuis la bonne adresse (socket « connectée » : le noyau jette le reste).
// Utilisé par le mode transmettre (main.go) et par internal/resolution.
package echange

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"time"

	"github.com/PiotrGc/racine/internal/message"
)

var errReponse = errors.New("réponse qui ne correspond pas à la question")

// Demander pose une question à un serveur, en UDP, puis en TCP si la réponse UDP est coupée. Le contexte borne la durée
// totale. recursion : « cherche pour moi », vrai vers un résolveur, faux vers un serveur qui fait autorité.
func Demander(ctx context.Context, serveur netip.AddrPort, q message.Question, recursion bool) (*message.Message, error) {
	r, err := demander(ctx, serveur, q, recursion, true)
	if err == nil && r.Code == message.CodeFormat {
		// Un vieux serveur peut refuser EDNS par un FORMERR (RFC 6891 § 7) : une seconde chance, sans.
		return demander(ctx, serveur, q, recursion, false)
	}
	return r, err
}

func demander(ctx context.Context, serveur netip.AddrPort, q message.Question, recursion, edns bool) (*message.Message, error) {
	var id [2]byte
	rand.Read(id[:]) // ne rend jamais d'erreur (documentation de crypto/rand)
	m := &message.Message{ID: binary.BigEndian.Uint16(id[:]), Recursion: recursion, Questions: []message.Question{q}}
	if edns {
		m.AjouterEDNS()
	}
	paquet, err := m.Ecrire()
	if err != nil {
		return nil, err
	}
	r, err := parUDP(ctx, serveur, m, paquet)
	if err == nil && r.Coupe {
		return parTCP(ctx, serveur, m, paquet)
	}
	return r, err
}

// correspond dit si r est la réponse à m. Un FORMERR peut revenir sans la question : le serveur n'a pas su la lire.
func correspond(r, m *message.Message) bool {
	if !r.Reponse || r.ID != m.ID || r.Operation != m.Operation {
		return false
	}
	if len(r.Questions) == 0 {
		return r.Code == message.CodeFormat && len(r.Reponses) == 0
	}
	return len(r.Questions) == 1 && r.Questions[0].Egale(m.Questions[0])
}

// connecter ouvre une socket neuve, limitée par le délai du contexte. fermer est à appeler dans tous les cas.
func connecter(ctx context.Context, reseau string, serveur netip.AddrPort) (c net.Conn, fermer func(), err error) {
	var d net.Dialer
	c, err = d.DialContext(ctx, reseau, serveur.String())
	if err != nil {
		return nil, nil, err
	}
	// Contexte fini (délai ou arrêt de racine) : une échéance déjà passée réveille la lecture en cours.
	arreter := context.AfterFunc(ctx, func() { c.SetDeadline(time.Unix(1, 0)) })
	return c, func() { arreter(); c.Close() }, nil
}

// parUDP envoie le paquet et attend. Un paquet illisible ou qui ne correspond pas est ignoré, et l'attente continue : si
// on abandonnait, il suffirait d'envoyer n'importe quoi pour empêcher la vraie réponse d'arriver.
func parUDP(ctx context.Context, serveur netip.AddrPort, m *message.Message, paquet []byte) (*message.Message, error) {
	c, fermer, err := connecter(ctx, "udp", serveur)
	if err != nil {
		return nil, err
	}
	defer fermer()
	if _, err := c.Write(paquet); err != nil {
		return nil, err
	}
	tampon := make([]byte, 4096) // plus que TailleUDP, qui est annoncée ; 64 Ko par requête feraient 32 Mo en pleine panne
	for {
		n, err := c.Read(tampon)
		if err != nil {
			return nil, err
		}
		if r, err := message.Lire(tampon[:n]); err == nil && correspond(r, m) {
			return r, nil
		}
	}
}

// parTCP pose la même question en TCP, où il n'y a qu'une réponse, sans limite de taille UDP.
func parTCP(ctx context.Context, serveur netip.AddrPort, m *message.Message, paquet []byte) (*message.Message, error) {
	c, fermer, err := connecter(ctx, "tcp", serveur)
	if err != nil {
		return nil, err
	}
	defer fermer()
	if err := EcrireTCP(c, paquet); err != nil {
		return nil, err
	}
	recu, err := LireTCP(c)
	if err != nil {
		return nil, err
	}
	r, err := message.Lire(recu)
	if err != nil {
		return nil, err
	}
	if !correspond(r, m) {
		return nil, errReponse
	}
	return r, nil
}

// LireTCP lit un message en TCP : deux octets de longueur, puis le message (RFC 1035 § 4.2.2).
func LireTCP(r io.Reader) ([]byte, error) {
	var longueur [2]byte
	if _, err := io.ReadFull(r, longueur[:]); err != nil {
		return nil, err
	}
	paquet := make([]byte, binary.BigEndian.Uint16(longueur[:]))
	_, err := io.ReadFull(r, paquet)
	return paquet, err
}

// EcrireTCP écrit la longueur et le message en une fois : un seul paquet sur le réseau.
func EcrireTCP(w io.Writer, paquet []byte) error {
	_, err := w.Write(append(binary.BigEndian.AppendUint16(make([]byte, 0, 2+len(paquet)), uint16(len(paquet))), paquet...))
	return err
}
