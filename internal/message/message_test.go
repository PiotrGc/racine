// Tests de la lecture et de l'écriture des messages : un exemple construit à part (exemples/reponse.bin, noms compressés),
// des paquets piégés, puis le fuzzing. Noms et adresses de documentation seulement.
package message

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

// nom lit un nom sûr, pour les tests.
func nom(t testing.TB, texte string) Nom {
	t.Helper()
	n, err := NomDepuisTexte(texte)
	if err != nil {
		t.Fatalf("%q : %v", texte, err)
	}
	return n
}

func exemple(t testing.TB) []byte {
	t.Helper()
	paquet, err := os.ReadFile("../../exemples/reponse.bin")
	if err != nil {
		t.Fatal(err)
	}
	return paquet
}

func TestLireExemple(t *testing.T) {
	m, err := Lire(exemple(t))
	if err != nil {
		t.Fatal(err)
	}
	attendu := `réponse 4660, NOERROR, récursion demandée, récursion possible
  question      www.example.org. A
  réponse       www.example.org. 300 CNAME example.org.
  réponse       example.org. 60 A 192.0.2.10
  autorité      example.org. 3600 SOA ns.example.org. admin.example.org. (minimum 900)
  additionnel   EDNS, 1232 octets acceptés en UDP
`
	if m.String() != attendu {
		t.Errorf("obtenu :\n%s\nattendu :\n%s", m, attendu)
	}
	if minimum, ok := m.Autorites[0].MinimumSOA(); !ok || minimum != 900 {
		t.Errorf("minimum du SOA : %d", minimum)
	}
	// Réécrit puis relu : le même sens, et les noms des enregistrements compressés.
	paquet, err := m.Ecrire()
	if err != nil {
		t.Fatal(err)
	}
	if relu, err := Lire(paquet); err != nil || !reflect.DeepEqual(m, relu) {
		t.Errorf("relu différent (%v) :\n%s", err, relu)
	}
	if bytes.Count(paquet, []byte("\x03www")) != 1 {
		t.Error("www écrit plus d'une fois : la compression ne marche pas")
	}
}

// TestTronque : couper l'exemple à n'importe quel endroit donne une erreur, jamais une panique ni un message.
func TestTronque(t *testing.T) {
	paquet := exemple(t)
	for n := range paquet {
		if _, err := Lire(paquet[:n]); err == nil {
			t.Errorf("coupé à %d octets : accepté", n)
		}
	}
	if _, err := Lire(append(paquet, 0)); !errors.Is(err, errSurplus) {
		t.Errorf("octet en trop : %v", err)
	}
}

// question rend un paquet d'une question dont le nom est donné en octets bruts.
func question(nom string) []byte {
	return []byte("\x00\x01\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00" + nom + "\x00\x01\x00\x01")
}

func TestNomsPieges(t *testing.T) {
	long := strings.Repeat("\x3f"+strings.Repeat("a", 63), 3) // 192 octets
	for _, cas := range []struct {
		quoi, nom string
		attendu   error
	}{
		{"pointeur vers lui-même", "\xc0\x0c", errPointeur},
		{"étiquette puis pointeur vers son début", "\x01a\xc0\x0c", errPointeur},
		{"pointeur vers la suite", "\xc0\x20", errPointeur},
		{"étiquette de type 01", "\x41" + strings.Repeat("a", 65) + "\x00", errNom},
		{"256 octets", long + "\x3e" + strings.Repeat("a", 62) + "\x00", errNom},
		{"255 octets", long + "\x3d" + strings.Repeat("a", 61) + "\x00", nil},
		{"la racine", "\x00", nil},
	} {
		if _, err := Lire(question(cas.nom)); !errors.Is(err, cas.attendu) {
			t.Errorf("%s : %v, attendu %v", cas.quoi, err, cas.attendu)
		}
	}
	// Deux noms qui se visent l'un l'autre : le premier vise en avant, donc il est refusé.
	croises := question("\xc0\x12")
	binary.BigEndian.PutUint16(croises[4:], 2)
	if _, err := Lire(append(croises, "\xc0\x0c\x00\x01\x00\x01"...)); !errors.Is(err, errPointeur) {
		t.Errorf("pointeurs croisés : %v", err)
	}
}

// TestChaineDePointeurs : 127 sauts passent, 128 non. Chaque pointeur vise le précédent, et le premier la racine.
func TestChaineDePointeurs(t *testing.T) {
	for sauts, attendu := range map[int]error{127: nil, 128: errPointeur} {
		paquet := []byte{0}
		for i := range sauts {
			paquet = binary.BigEndian.AppendUint16(paquet, 0xC000|uint16(max(0, 2*i-1)))
		}
		if _, _, err := lireNom(paquet, len(paquet)-2); !errors.Is(err, attendu) {
			t.Errorf("%d sauts : %v, attendu %v", sauts, err, attendu)
		}
	}
}

func TestDonneesInvalides(t *testing.T) {
	for _, cas := range []struct {
		quoi    string
		t       Type
		donnees string
	}{
		{"A de 3 octets", TypeA, "\x01\x02\x03"},
		{"AAAA de 4 octets", TypeAAAA, "\x01\x02\x03\x04"},
		{"CNAME suivi d'un octet", TypeCNAME, "\x01a\x00\x00"},
		{"SOA sans ses nombres", TypeSOA, "\x01a\x00\x01b\x00"},
		{"MX d'un octet", TypeMX, "\x00"},
		{"nom qui dépasse les données", TypeNS, "\x05ab"},
	} {
		m := &Message{Reponses: []Enregistrement{{Nom: Racine, Type: cas.t, Classe: ClasseIN, Donnees: []byte(cas.donnees)}}}
		paquet, err := m.Ecrire()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Lire(paquet); err == nil {
			t.Errorf("%s : accepté", cas.quoi)
		}
	}
}

func TestTypeInconnu(t *testing.T) {
	m := &Message{Reponses: []Enregistrement{{Nom: Racine, Type: 9999, Classe: ClasseIN, Donnees: []byte{0xC0, 0x00}}}}
	paquet, _ := m.Ecrire()
	relu, err := Lire(paquet)
	if err != nil || !bytes.Equal(relu.Reponses[0].Donnees, []byte{0xC0, 0x00}) {
		t.Errorf("les données d'un type inconnu doivent passer telles quelles : %v, %v", relu, err)
	}
	if got := relu.Reponses[0].String(); got != `. 0 TYPE9999 \# 2 c000` {
		t.Errorf("affichage : %s", got)
	}
}

func TestNom(t *testing.T) {
	for _, mauvais := range []string{"a..b", ".a", strings.Repeat("a", 64), strings.Repeat("a.", 128), "é.test", "a b"} {
		if _, err := NomDepuisTexte(mauvais); err == nil {
			t.Errorf("%q accepté", mauvais)
		}
	}
	pub := nom(t, "pub.test")
	for texte, attendu := range map[string]bool{"pub.test": true, "a.PUB.Test.": true, "b.a.pub.test": true, "monpub.test": false, "test": false} {
		if nom(t, texte).Dans(pub) != attendu {
			t.Errorf("%s dans pub.test : attendu %v", texte, attendu)
		}
	}
	if !pub.Dans(Racine) {
		t.Error("tout nom est dans la racine")
	}
	if n := nom(t, "www.example.org"); n.Etiquettes() != 3 || n.Garder(2) != nom(t, "example.org") || n.Garder(0) != Racine || n.Garder(9) != n {
		t.Error("Etiquettes ou Garder")
	}
	// Un point ou un ordre pour le terminal DANS une étiquette : échappés.
	if got := Nom("\x04a.\x1bb\x00").String(); got != `a\046\027b.` {
		t.Errorf("échappement : %s", got)
	}
}

func TestEDNS(t *testing.T) {
	m := &Message{}
	if taille, ok := m.EDNS(); ok || taille != 512 {
		t.Errorf("sans EDNS : %d, %v", taille, ok)
	}
	m.AjouterEDNS()
	if taille, ok := m.EDNS(); !ok || taille != TailleUDP {
		t.Errorf("avec EDNS : %d, %v", taille, ok)
	}
	m.Additionnels[0].Classe = 100
	if taille, _ := m.EDNS(); taille != 512 {
		t.Errorf("une taille sous 512 se lit 512 : %d", taille)
	}
}

// FuzzLire : aucun paquet ne fait paniquer la lecture ni l'affichage, et ce qui se lit se réécrit avec le même sens.
func FuzzLire(f *testing.F) {
	f.Add(exemple(f))
	f.Add(question("\xc0\x0c"))
	f.Fuzz(func(t *testing.T, paquet []byte) {
		m, err := Lire(paquet)
		if err != nil {
			return
		}
		_ = m.String()
		reecrit, err := m.Ecrire()
		if errors.Is(err, errTaille) {
			return // les noms des données ne sont plus compressés : le message peut dépasser la limite
		}
		if err != nil {
			t.Fatal(err)
		}
		relu, err := Lire(reecrit)
		if err != nil || !reflect.DeepEqual(m, relu) {
			t.Fatalf("relu différent : %v\n%v\n%v", err, m, relu)
		}
	})
}
