// Package message lit et écrit les messages DNS, à la main, d'après la RFC 1035 § 4. Un message a cinq parties :
//
//	en-tête (12 octets) | question | réponses | autorités | additionnels
//
// Tout paquet est hostile : chaque longueur est vérifiée avant d'être utilisée, et une erreur rend une erreur, jamais
// une panique (FuzzLire le vérifie). Utilisé par tous les autres paquets de racine.
package message

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
)

var (
	errTronque  = errors.New("paquet tronqué")
	errPointeur = errors.New("pointeur de compression qui ne vise pas en arrière")
	errSurplus  = errors.New("octets en trop à la fin du paquet")
	errDonnees  = errors.New("données d'enregistrement invalides")
	errTaille   = errors.New("message de plus de 65 535 octets")
)

const tailleEnTete = 12

// Type est le type d'un enregistrement. Ceux que racine ne connaît pas passent tels quels.
type Type uint16

const (
	TypeA     Type = 1  // une adresse IPv4
	TypeNS    Type = 2  // un serveur de la zone
	TypeCNAME Type = 5  // « voir cet autre nom »
	TypeSOA   Type = 6  // la fiche de la zone
	TypePTR   Type = 12 // le nom d'une adresse
	TypeMX    Type = 15 // le serveur de mail
	TypeTXT   Type = 16
	TypeAAAA  Type = 28 // une adresse IPv6
	TypeSRV   Type = 33
	TypeDS    Type = 43 // empreinte DNSSEC, rangée dans la zone du PARENT
	TypeOPT   Type = 41 // EDNS : pas un vrai enregistrement, voir edns.go
	TypeHTTPS Type = 65
	TypeIXFR  Type = 251 // copie d'une zone entière
	TypeAXFR  Type = 252
	TypeANY   Type = 255
)

var nomsDesTypes = map[Type]string{TypeA: "A", TypeNS: "NS", TypeCNAME: "CNAME", TypeSOA: "SOA", TypePTR: "PTR",
	TypeMX: "MX", TypeTXT: "TXT", TypeAAAA: "AAAA", TypeSRV: "SRV", TypeOPT: "OPT", TypeHTTPS: "HTTPS", TypeDS: "DS",
	TypeIXFR: "IXFR", TypeAXFR: "AXFR", TypeANY: "ANY"}

// String rend le nom du type, ou TYPE123 pour un type inconnu (RFC 3597 § 5).
func (t Type) String() string {
	if nom, ok := nomsDesTypes[t]; ok {
		return nom
	}
	return fmt.Sprintf("TYPE%d", uint16(t))
}

// TypeDepuisTexte est l'inverse de String, pour la ligne de commande.
func TypeDepuisTexte(texte string) (Type, error) {
	for t, nom := range nomsDesTypes {
		if nom == texte {
			return t, nil
		}
	}
	return 0, fmt.Errorf("type %q inconnu", texte)
}

// ClasseIN est la seule classe utilisée aujourd'hui : Internet.
const ClasseIN uint16 = 1

// Code est le résultat d'une demande (RFC 1035 § 4.1.1).
type Code uint8

const (
	CodeOK       Code = 0
	CodeFormat   Code = 1 // FORMERR : question illisible
	CodeEchec    Code = 2 // SERVFAIL : pas réussi à trouver
	CodeInconnu  Code = 3 // NXDOMAIN : ce nom n'existe pas
	CodePasPrevu Code = 4 // NOTIMP : demande non prise en charge
	CodeRefuse   Code = 5 // REFUSED
)

func (c Code) String() string {
	noms := [...]string{"NOERROR", "FORMERR", "SERVFAIL", "NXDOMAIN", "NOTIMP", "REFUSED"}
	if int(c) < len(noms) {
		return noms[c]
	}
	return fmt.Sprintf("RCODE%d", uint8(c))
}

// Question : un nom, et le type d'enregistrement voulu.
type Question struct {
	Nom    Nom
	Type   Type
	Classe uint16
}

func (q Question) String() string { return q.Nom.String() + " " + q.Type.String() }

// Egale compare deux questions. Un serveur peut répondre avec d'autres majuscules.
func (q Question) Egale(autre Question) bool {
	return q.Type == autre.Type && q.Classe == autre.Classe && q.Nom.Egal(autre.Nom)
}

// Enregistrement est une ligne de l'annuaire. Donnees est la forme du paquet, mais SANS compression : un pointeur n'a de
// sens que dans son paquet d'origine, et ces données finiront dans un autre. Adresse, Cible et MinimumSOA les lisent.
type Enregistrement struct {
	Nom     Nom
	Type    Type
	Classe  uint16
	TTL     uint32 // durée de vie, en secondes
	Donnees []byte
}

// Message est un message DNS complet, question ou réponse.
type Message struct {
	ID          uint16
	Reponse     bool // QR
	Operation   uint8
	Autorite    bool // AA : le serveur détient la vraie réponse
	Coupe       bool // TC : réponse trop longue, redemander en TCP
	Recursion   bool // RD : « cherche pour moi »
	RecursionOK bool // RA : « je sais chercher »
	Verifie     bool // AD : vérifié par DNSSEC ; racine ne l'affirme jamais
	SansVerif   bool // CD
	Code        Code

	Questions    []Question
	Reponses     []Enregistrement
	Autorites    []Enregistrement
	Additionnels []Enregistrement
}

// Lire décode un paquet entier. Des octets en trop à la fin sont refusés : un message correct n'en a pas.
func Lire(paquet []byte) (*Message, error) {
	if len(paquet) < tailleEnTete {
		return nil, errTronque
	}
	drapeaux := binary.BigEndian.Uint16(paquet[2:])
	bit := func(n int) bool { return drapeaux>>n&1 == 1 }
	m := &Message{ID: binary.BigEndian.Uint16(paquet), Reponse: bit(15), Operation: uint8(drapeaux >> 11 & 0xF),
		Autorite: bit(10), Coupe: bit(9), Recursion: bit(8), RecursionOK: bit(7), Verifie: bit(5), SansVerif: bit(4),
		Code: Code(drapeaux & 0xF)}

	position := tailleEnTete
	// Les nombres annoncés vont jusqu'à 65 535 : rien n'est réservé d'avance, un paquet court s'arrête en erreur.
	for range binary.BigEndian.Uint16(paquet[4:]) {
		nom, suite, err := lireNom(paquet, position)
		if err != nil {
			return nil, err
		}
		if suite+4 > len(paquet) {
			return nil, errTronque
		}
		m.Questions = append(m.Questions, Question{nom, Type(binary.BigEndian.Uint16(paquet[suite:])), binary.BigEndian.Uint16(paquet[suite+2:])})
		position = suite + 4
	}
	for i, section := range []*[]Enregistrement{&m.Reponses, &m.Autorites, &m.Additionnels} {
		for range binary.BigEndian.Uint16(paquet[6+2*i:]) {
			e, suite, err := lireEnregistrement(paquet, position)
			if err != nil {
				return nil, err
			}
			*section = append(*section, e)
			position = suite
		}
	}
	if position != len(paquet) {
		return nil, errSurplus
	}
	return m, nil
}

// lireEnregistrement lit nom, type, classe, TTL, longueur, données.
func lireEnregistrement(paquet []byte, position int) (Enregistrement, int, error) {
	var e Enregistrement
	nom, position, err := lireNom(paquet, position)
	if err != nil {
		return e, 0, err
	}
	if position+10 > len(paquet) {
		return e, 0, errTronque
	}
	e = Enregistrement{Nom: nom, Type: Type(binary.BigEndian.Uint16(paquet[position:])),
		Classe: binary.BigEndian.Uint16(paquet[position+2:]), TTL: binary.BigEndian.Uint32(paquet[position+4:])}
	if e.TTL > 1<<31-1 && e.Type != TypeOPT {
		e.TTL = 0 // un TTL négatif compte pour 0 (RFC 2181 § 8) ; celui d'OPT n'est pas une durée
	}
	debut := position + 10
	fin := debut + int(binary.BigEndian.Uint16(paquet[position+8:]))
	if fin > len(paquet) {
		return e, 0, errTronque
	}
	e.Donnees, err = lireDonnees(paquet, e.Type, debut, fin)
	return e, fin, err
}

// nomsDansDonnees : pour les types dont les données contiennent des noms, le nombre d'octets avant le premier nom, le
// nombre de noms, et le nombre d'octets après. Ce sont les types que les serveurs ont le droit de compresser (RFC 3597
// § 4), plus SRV, que certains compressent quand même.
var nomsDansDonnees = map[Type]struct{ avant, noms, apres int }{
	TypeNS: {0, 1, 0}, TypeCNAME: {0, 1, 0}, TypePTR: {0, 1, 0}, TypeMX: {2, 1, 0}, TypeSRV: {6, 1, 0}, TypeSOA: {0, 2, 20},
}

// lireDonnees copie les données de paquet[debut:fin], en remplaçant les noms compressés par leur forme entière.
func lireDonnees(paquet []byte, t Type, debut, fin int) ([]byte, error) {
	switch {
	case t == TypeA && fin-debut != 4, t == TypeAAAA && fin-debut != 16:
		return nil, errDonnees
	}
	forme, ok := nomsDansDonnees[t]
	if !ok {
		return append([]byte(nil), paquet[debut:fin]...), nil // une copie : le tampon du paquet est réutilisé
	}
	if debut+forme.avant > fin {
		return nil, errDonnees
	}
	donnees := append([]byte(nil), paquet[debut:debut+forme.avant]...)
	position := debut + forme.avant
	for range forme.noms {
		nom, suite, err := lireNom(paquet[:fin], position)
		if err != nil {
			return nil, err
		}
		donnees = append(donnees, nom...)
		position = suite
	}
	if fin-position != forme.apres {
		return nil, errDonnees
	}
	return append(donnees, paquet[position:fin]...), nil
}

// Adresse rend l'adresse d'un enregistrement A ou AAAA.
func (e Enregistrement) Adresse() (netip.Addr, bool) {
	if e.Type != TypeA && e.Type != TypeAAAA {
		return netip.Addr{}, false
	}
	return netip.AddrFromSlice(e.Donnees)
}

// Cible rend le nom visé par un CNAME, un NS ou un PTR.
func (e Enregistrement) Cible() (Nom, bool) {
	if e.Type != TypeCNAME && e.Type != TypeNS && e.Type != TypePTR {
		return "", false
	}
	return Nom(e.Donnees), true
}

// MinimumSOA rend le dernier nombre d'un SOA : combien de temps garder un « ce nom n'existe pas » (RFC 2308 § 4).
func (e Enregistrement) MinimumSOA() (uint32, bool) {
	if e.Type != TypeSOA || len(e.Donnees) < 20 {
		return 0, false
	}
	return binary.BigEndian.Uint32(e.Donnees[len(e.Donnees)-4:]), true
}

// Ecrire encode le message. Les noms en tête des enregistrements sont compressés, ceux des données non : c'est permis,
// et le gain est surtout là, puisque le nom demandé est répété à chaque ligne.
func (m *Message) Ecrire() ([]byte, error) {
	var drapeaux uint16
	for n, b := range map[int]bool{15: m.Reponse, 10: m.Autorite, 9: m.Coupe, 8: m.Recursion, 7: m.RecursionOK, 5: m.Verifie, 4: m.SansVerif} {
		if b {
			drapeaux |= 1 << n
		}
	}
	drapeaux |= uint16(m.Operation&0xF)<<11 | uint16(m.Code&0xF)
	paquet := make([]byte, 0, 512)
	paquet = binary.BigEndian.AppendUint16(paquet, m.ID)
	paquet = binary.BigEndian.AppendUint16(paquet, drapeaux)
	for _, nombre := range []int{len(m.Questions), len(m.Reponses), len(m.Autorites), len(m.Additionnels)} {
		if nombre > 65535 {
			return nil, errTaille
		}
		paquet = binary.BigEndian.AppendUint16(paquet, uint16(nombre))
	}

	dejaEcrits := map[Nom]int{} // la position de chaque nom (et de chaque fin de nom) déjà écrit
	for _, q := range m.Questions {
		paquet = ecrireNom(paquet, q.Nom, dejaEcrits)
		paquet = binary.BigEndian.AppendUint16(paquet, uint16(q.Type))
		paquet = binary.BigEndian.AppendUint16(paquet, q.Classe)
		if len(paquet) > 65535 {
			return nil, errTaille
		}
	}
	for _, section := range [][]Enregistrement{m.Reponses, m.Autorites, m.Additionnels} {
		for _, e := range section {
			if len(e.Donnees) > 65535 {
				return nil, errDonnees
			}
			paquet = ecrireNom(paquet, e.Nom, dejaEcrits)
			paquet = binary.BigEndian.AppendUint16(paquet, uint16(e.Type))
			paquet = binary.BigEndian.AppendUint16(paquet, e.Classe)
			paquet = binary.BigEndian.AppendUint32(paquet, e.TTL)
			paquet = binary.BigEndian.AppendUint16(paquet, uint16(len(e.Donnees)))
			paquet = append(paquet, e.Donnees...)
			if len(paquet) > 65535 {
				return nil, errTaille
			}
		}
	}
	return paquet, nil
}

// ecrireNom écrit un nom, en remplaçant par un pointeur la fin déjà présente plus haut. La comparaison garde les
// majuscules : le client doit retrouver son nom exactement comme il l'a écrit.
func ecrireNom(paquet []byte, n Nom, dejaEcrits map[Nom]int) []byte {
	for ; len(n) > 1; n = n.Parent() {
		if position, ok := dejaEcrits[n]; ok {
			return binary.BigEndian.AppendUint16(paquet, 0xC000|uint16(position))
		}
		if len(paquet) < 1<<14 { // un pointeur ne sait pas viser plus loin
			dejaEcrits[n] = len(paquet)
		}
		paquet = append(paquet, n[:1+int(n[0])]...)
	}
	return append(paquet, 0)
}
