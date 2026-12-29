// Package fauxdns lance de faux serveurs DNS sur la machine, pour les tests : aucun test ne dépend d'Internet. Le
// test choisit ce que répond le serveur : la vérité, un mensonge, plusieurs réponses, ou rien.
package fauxdns

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"syscall"
	"testing"

	"github.com/PiotrGc/racine/internal/echange"
	"github.com/PiotrGc/racine/internal/message"
)

// Repondre rend les messages à envoyer, dans l'ordre. Aucun : le serveur reste muet.
type Repondre func(q *message.Message, tcp bool) []*message.Message

// Lancer écoute en UDP et en TCP sur cette adresse (port 0 : au choix du noyau) jusqu'à la fin du test.
func Lancer(t testing.TB, adresse string, repondre Repondre) netip.AddrPort {
	t.Helper()
	tcp, err := net.Listen("tcp", adresse)
	if err != nil {
		t.Fatal(err)
	}
	reelle := tcp.Addr().(*net.TCPAddr).AddrPort()
	udp, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(reelle))
	if err != nil {
		tcp.Close()
		if strings.HasSuffix(adresse, ":0") && errors.Is(err, syscall.EADDRINUSE) {
			return Lancer(t, adresse, repondre) // le port choisi en TCP était pris en UDP : en demander un autre
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { tcp.Close(); udp.Close() })
	go func() {
		tampon := make([]byte, 65535)
		for {
			n, client, err := udp.ReadFromUDPAddrPort(tampon)
			if err != nil {
				return
			}
			q, err := message.Lire(tampon[:n])
			if err != nil {
				continue
			}
			go func() {
				for _, r := range repondre(q, false) {
					if paquet, err := r.Ecrire(); err == nil {
						udp.WriteToUDPAddrPort(paquet, client)
					}
				}
			}()
		}
	}()
	go func() {
		for {
			c, err := tcp.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				paquet, err := echange.LireTCP(c)
				if err != nil {
					return
				}
				q, err := message.Lire(paquet)
				if err != nil {
					return
				}
				for _, r := range repondre(q, true) {
					if paquet, err := r.Ecrire(); err == nil {
						echange.EcrireTCP(c, paquet)
					}
				}
			}()
		}
	}()
	return reelle
}

// Nom lit un nom écrit dans un test. Une erreur est une faute du test : panique.
func Nom(texte string) message.Nom {
	n, err := message.NomDepuisTexte(texte)
	if err != nil {
		panic(texte + " : " + err.Error())
	}
	return n
}

// Question fabrique une question de classe IN.
func Question(nom string, t message.Type) message.Question {
	return message.Question{Nom: Nom(nom), Type: t, Classe: message.ClasseIN}
}

// Reponse fabrique une réponse correcte à q, avec ces enregistrements.
func Reponse(q *message.Message, enregistrements ...message.Enregistrement) *message.Message {
	return &message.Message{ID: q.ID, Reponse: true, Autorite: true, Questions: q.Questions, Reponses: enregistrements}
}

// Ligne fabrique un enregistrement. La valeur est une adresse pour A et AAAA, un nom pour CNAME et NS.
func Ligne(nom string, t message.Type, ttl uint32, valeur string) message.Enregistrement {
	e := message.Enregistrement{Nom: Nom(nom), Type: t, Classe: message.ClasseIN, TTL: ttl}
	switch t {
	case message.TypeA, message.TypeAAAA:
		e.Donnees = netip.MustParseAddr(valeur).AsSlice()
	case message.TypeCNAME, message.TypeNS:
		e.Donnees = []byte(Nom(valeur))
	default:
		e.Donnees = []byte(valeur)
	}
	return e
}

// SOA fabrique la fiche d'une zone, avec son minimum (la durée des réponses négatives).
func SOA(zone string, ttl, minimum uint32) message.Enregistrement {
	sous := strings.TrimPrefix(zone, ".") // la racine
	donnees := append([]byte(Nom("ns."+sous)), Nom("admin."+sous)...)
	donnees = append(donnees, make([]byte, 16)...)
	donnees = append(donnees, byte(minimum>>24), byte(minimum>>16), byte(minimum>>8), byte(minimum))
	return message.Enregistrement{Nom: Nom(zone), Type: message.TypeSOA, Classe: message.ClasseIN, TTL: ttl, Donnees: donnees}
}
