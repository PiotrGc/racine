// Les noms de domaine. Dans un paquet, « www.example.org » s'écrit par étiquettes précédées de leur longueur :
// 3www7example3org0. racine garde les noms sous cette forme, partout : une étiquette peut contenir n'importe quel
// octet, même un point, et le texte « a.b » serait alors ambigu. La forme lisible ne sert qu'à l'affichage.
//
// Normes : RFC 1035 § 3.1 (étiquettes) et § 4.1.4 (compression), RFC 4343 (majuscules et minuscules se valent).
package message

import (
	"errors"
	"fmt"
	"strings"
)

// Limites de la RFC 1035 § 2.3.4.
const (
	maxNom       = 255
	maxEtiquette = 63
	maxSauts     = 127 // un nom de 255 octets n'a jamais plus d'étiquettes que ça
)

// Nom est un nom de domaine dans la forme du paquet, sans compression, zéro final compris. Toujours valide quand il
// sort de ce paquet Go : les autres peuvent le découper sans vérifier.
type Nom string

// Racine est le nom vide, le sommet de l'annuaire : un seul octet, 0.
const Racine Nom = "\x00"

var errNom = errors.New("nom invalide")

// NomDepuisTexte lit « www.example.org » (le point final est facultatif). Sert à la ligne de commande et aux listes,
// pas aux paquets. Seules les lettres, les chiffres, « - » et « _ » sont acceptés : un nom accentué doit déjà être
// sous sa forme xn--.
func NomDepuisTexte(texte string) (Nom, error) {
	texte = strings.TrimSuffix(texte, ".")
	if texte == "" {
		return Racine, nil
	}
	var b strings.Builder
	for etiquette := range strings.SplitSeq(texte, ".") {
		if etiquette == "" || len(etiquette) > maxEtiquette {
			return "", errNom
		}
		b.WriteByte(byte(len(etiquette)))
		for _, c := range []byte(etiquette) {
			if !lettreOuChiffre(c) && c != '-' && c != '_' {
				return "", errNom
			}
			b.WriteByte(c)
		}
	}
	b.WriteByte(0)
	if b.Len() > maxNom {
		return "", errNom
	}
	return Nom(b.String()), nil
}

func lettreOuChiffre(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// String rend le nom lisible, avec son point final. Tout octet qui n'est pas une lettre, un chiffre, « - » ou « _ »
// devient \123 (sa valeur en décimal) : un nom vient d'Internet, il ne doit ni piloter le terminal, ni casser une
// ligne du journal.
func (n Nom) String() string {
	if n == Racine {
		return "."
	}
	var b strings.Builder
	for reste := n; len(reste) > 1; reste = reste.Parent() {
		for _, c := range []byte(reste[1 : 1+int(reste[0])]) {
			if lettreOuChiffre(c) || c == '-' || c == '_' {
				b.WriteByte(c)
			} else {
				fmt.Fprintf(&b, "\\%03d", c)
			}
		}
		b.WriteByte('.')
	}
	return b.String()
}

// Cle rend le nom en minuscules, pour comparer et chercher. Seules les lettres ASCII changent ; les octets de longueur
// (63 au plus) sont en dessous de « A », donc jamais touchés.
func (n Nom) Cle() Nom {
	for i := range len(n) {
		if n[i] >= 'A' && n[i] <= 'Z' {
			b := []byte(n)
			for j, c := range b {
				if c >= 'A' && c <= 'Z' {
					b[j] = c + 'a' - 'A'
				}
			}
			return Nom(b)
		}
	}
	return n
}

// Egal compare deux noms sans tenir compte des majuscules.
func (n Nom) Egal(autre Nom) bool { return len(n) == len(autre) && n.Cle() == autre.Cle() }

// Parent retire la première étiquette : www.example.org → example.org. La racine est son propre parent.
func (n Nom) Parent() Nom {
	if len(n) <= 1 {
		return Racine
	}
	return n[1+int(n[0]):]
}

// Etiquettes compte les étiquettes : 0 pour la racine, 3 pour www.example.org.
func (n Nom) Etiquettes() int {
	nombre := 0
	for ; len(n) > 1; n = n.Parent() {
		nombre++
	}
	return nombre
}

// Garder rend les n dernières étiquettes du nom : www.example.org gardé à 2 donne example.org.
func (n Nom) Garder(nombre int) Nom {
	for i := n.Etiquettes(); i > nombre; i-- {
		n = n.Parent()
	}
	return n
}

// Dans dit si n est la zone elle-même ou un nom en dessous. La comparaison se fait étiquette par étiquette :
// monpub.test n'est pas dans pub.test, même si le texte finit pareil.
func (n Nom) Dans(zone Nom) bool {
	return n.Garder(zone.Etiquettes()).Egal(zone)
}

// lireNom lit un nom dans un paquet à partir de la position debut, et rend la position qui suit. Un nom peut finir par
// un pointeur : deux octets qui disent « la suite est déjà écrite plus haut, à telle position ».
//
// Un paquet piégé peut contenir un pointeur qui vise lui-même, ou deux qui se visent l'un l'autre : la lecture
// tournerait sans fin. Ici, chaque saut doit viser AVANT le morceau en cours. Les positions ne font que descendre, donc
// la boucle finit toujours. maxSauts évite en plus qu'un gros paquet fait de milliers de pointeurs à la chaîne, relue
// pour chaque nom, ne coûte beaucoup de calcul.
func lireNom(paquet []byte, debut int) (Nom, int, error) {
	var nom [maxNom]byte
	taille := 0
	position, suite := debut, -1 // suite : où reprendre dans le paquet, fixée au premier saut
	limite := debut              // un pointeur doit viser strictement avant
	sauts := 0
	for {
		if position >= len(paquet) {
			return "", 0, errTronque
		}
		longueur := int(paquet[position])
		switch longueur & 0xC0 { // les deux premiers bits disent ce que c'est
		case 0x00: // une étiquette
			fin := position + 1 + longueur
			if fin > len(paquet) {
				return "", 0, errTronque
			}
			// Le zéro final passe aussi par ici : une étiquette qui remplit les 255 octets est refusée au tour suivant.
			if taille+1+longueur > maxNom {
				return "", 0, errNom
			}
			taille += copy(nom[taille:], paquet[position:fin])
			position = fin
			if longueur == 0 {
				if suite < 0 {
					suite = position
				}
				return Nom(nom[:taille]), suite, nil
			}
		case 0xC0: // un pointeur, sur 14 bits
			if position+2 > len(paquet) {
				return "", 0, errTronque
			}
			cible := (longueur&0x3F)<<8 | int(paquet[position+1])
			if suite < 0 {
				suite = position + 2
			}
			if sauts++; sauts > maxSauts {
				return "", 0, errPointeur
			}
			if cible >= limite {
				return "", 0, errPointeur
			}
			position, limite = cible, cible
		default: // 01 et 10 : jamais servis (RFC 6891 § 5)
			return "", 0, errNom
		}
	}
}
