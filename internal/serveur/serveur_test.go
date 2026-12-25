// Tests du serveur : ce qu'il accepte, ce qu'il refuse, ce qu'il coupe, et son arrêt.
package serveur

import (
	"context"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/PiotrGc/racine/internal/echange"
	"github.com/PiotrGc/racine/internal/fauxdns"
	"github.com/PiotrGc/racine/internal/message"
)

func TestVerifierAdresse(t *testing.T) {
	for _, cas := range []struct {
		adresse     string
		reseauPrive bool
		acceptee    bool
	}{
		{"127.0.0.1:5300", false, true}, {"[::1]:5300", false, true},
		{"172.18.0.5:5300", false, false}, {"172.18.0.5:5300", true, true},
		{"0.0.0.0:5300", true, false}, {"[::]:5300", true, false}, {":5300", true, false},
		{"192.0.2.1:5300", true, false}, {"localhost:5300", true, false}, {"127.0.0.1", true, false},
	} {
		if err := VerifierAdresse(cas.adresse, cas.reseauPrive); (err == nil) != cas.acceptee {
			t.Errorf("%s (privé %v) : %v", cas.adresse, cas.reseauPrive, err)
		}
	}
}

// lancer ouvre un serveur qui rend n adresses, et l'arrête à la fin du test.
func lancer(t *testing.T, n int) netip.AddrPort {
	t.Helper()
	s, err := Ouvrir("127.0.0.1:0", func(_ context.Context, _ netip.Addr, q message.Question) *message.Message {
		r := &message.Message{ID: 1, Autorite: true}
		for range n {
			r.Reponses = append(r.Reponses, fauxdns.Ligne("exemple.test", message.TypeA, 60, "192.0.2.1"))
		}
		return r
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, arreter := context.WithCancel(context.Background())
	fini := make(chan error, 1)
	go func() { fini <- s.Servir(ctx) }()
	t.Cleanup(func() {
		arreter()
		select {
		case err := <-fini:
			if err != nil {
				t.Errorf("arrêt : %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("le serveur ne s'arrête pas")
		}
	})
	return s.Adresse()
}

func TestRepondre(t *testing.T) {
	adresse := lancer(t, 2)
	for _, cas := range []struct {
		q    message.Question
		code message.Code
		n    int
	}{
		{fauxdns.Question("Exemple.test", message.TypeA), message.CodeOK, 2},
		{fauxdns.Question("exemple.test", message.TypeANY), message.CodeRefuse, 0},
		{fauxdns.Question("exemple.test", message.TypeAXFR), message.CodeRefuse, 0},
		{message.Question{Nom: message.Racine, Type: message.TypeTXT, Classe: 3}, message.CodeRefuse, 0}, // classe CHAOS
	} {
		r, err := echange.Demander(t.Context(), adresse, cas.q, true)
		if err != nil || r.Code != cas.code || len(r.Reponses) != cas.n {
			t.Errorf("%v : %v, %v", cas.q, r, err)
			continue
		}
		if r.Autorite || !r.RecursionOK || !r.Recursion || r.Questions[0].Nom != cas.q.Nom {
			t.Errorf("%v : drapeaux ou question changés : %v", cas.q, r)
		}
	}
}

// envoyer envoie un paquet brut en UDP et rend la réponse, ou nil après un court délai.
func envoyer(t *testing.T, adresse netip.AddrPort, paquet []byte) *message.Message {
	t.Helper()
	c, err := net.Dial("udp", adresse.String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write(paquet)
	c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	tampon := make([]byte, 65535)
	n, err := c.Read(tampon)
	if err != nil {
		return nil
	}
	r, err := message.Lire(tampon[:n])
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPaquetsEtranges(t *testing.T) {
	adresse := lancer(t, 100) // 100 adresses : 1600 octets et plus
	encoder := func(m *message.Message) []byte {
		paquet, err := m.Ecrire()
		if err != nil {
			t.Fatal(err)
		}
		return paquet
	}
	question := []message.Question{fauxdns.Question("exemple.test", message.TypeA)}
	if r := envoyer(t, adresse, encoder(&message.Message{ID: 7, Reponse: true, Questions: question})); r != nil {
		t.Errorf("une réponse reçue comme question doit être ignorée : %v", r)
	}
	if r := envoyer(t, adresse, []byte{1, 2, 3}); r != nil {
		t.Errorf("paquet sans en-tête : %v", r)
	}
	if r := envoyer(t, adresse, []byte("\x00\x07\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00")); r == nil || r.Code != message.CodeFormat || r.ID != 7 {
		t.Errorf("question illisible : %v", r)
	}
	if r := envoyer(t, adresse, encoder(&message.Message{ID: 7})); r == nil || r.Code != message.CodeFormat {
		t.Errorf("aucune question : %v", r)
	}
	beaucoup := &message.Message{ID: 7}
	for range 500 {
		beaucoup.Questions = append(beaucoup.Questions, question[0])
	}
	if r := envoyer(t, adresse, encoder(beaucoup)); r == nil || r.Code != message.CodeFormat || len(r.Questions) != 0 {
		t.Errorf("500 questions : %v", r)
	}
	if r := envoyer(t, adresse, encoder(&message.Message{ID: 7, Operation: 5, Questions: question})); r == nil || r.Code != message.CodePasPrevu {
		t.Errorf("mise à jour (opération 5) : %v", r)
	}
	if r := envoyer(t, adresse, encoder(&message.Message{ID: 7, Questions: question})); r == nil || !r.Coupe || len(r.Reponses) != 0 {
		t.Errorf("réponse trop longue pour l'UDP : %v", r)
	}
	// Le même client, qui sait passer en TCP, reçoit tout.
	if r, err := echange.Demander(t.Context(), adresse, question[0], true); err != nil || len(r.Reponses) != 100 {
		t.Errorf("en TCP : %v", err)
	}
}

// TestTCPBorne : au-delà de maxTCP connexions muettes, la suivante est fermée tout de suite, et l'UDP répond toujours.
func TestTCPBorne(t *testing.T) {
	adresse := lancer(t, 1)
	for range maxTCP {
		c, err := net.Dial("tcp", adresse.String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	c, err := net.Dial("tcp", adresse.String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("connexion de trop : %v, attendu EOF", err)
	}
	if _, err := echange.Demander(t.Context(), adresse, fauxdns.Question("exemple.test", message.TypeA), true); err != nil {
		t.Errorf("UDP pendant ce temps : %v", err)
	}
}
