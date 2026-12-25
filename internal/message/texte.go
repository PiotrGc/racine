// L'affichage d'un message, pour « racine -lire » et « racine -trace ». Proche de celui de dig, pour comparer.
package message

import (
	"encoding/hex"
	"fmt"
	"strings"
)

// Valeur rend les données sous une forme lisible. Un texte (TXT) est échappé, un type inconnu est en hexadécimal
// (RFC 3597 § 5) : rien de ce qui vient d'Internet n'arrive brut dans le terminal.
func (e Enregistrement) Valeur() string {
	if a, ok := e.Adresse(); ok {
		return a.String()
	}
	if n, ok := e.Cible(); ok {
		return n.String()
	}
	switch e.Type {
	case TypeSOA:
		serveur, suite, err := lireNom(e.Donnees, 0)
		if err == nil {
			minimum, _ := e.MinimumSOA()
			contact, _, _ := lireNom(e.Donnees, suite)
			return fmt.Sprintf("%s %s (minimum %d)", serveur, contact, minimum)
		}
	case TypeMX:
		if n, _, err := lireNom(e.Donnees, min(2, len(e.Donnees))); err == nil {
			return fmt.Sprintf("%d %s", int(e.Donnees[0])<<8|int(e.Donnees[1]), n)
		}
	case TypeTXT:
		var morceaux []string
		for d := e.Donnees; len(d) > 0; {
			fin := min(1+int(d[0]), len(d))
			morceaux = append(morceaux, fmt.Sprintf("%+q", d[1:fin])) // %+q échappe tout ce qui n'est pas ASCII
			d = d[fin:]
		}
		return strings.Join(morceaux, " ")
	}
	return fmt.Sprintf("\\# %d %s", len(e.Donnees), hex.EncodeToString(e.Donnees))
}

func (e Enregistrement) String() string {
	if e.Type == TypeOPT {
		return fmt.Sprintf("EDNS, %d octets acceptés en UDP", e.Classe)
	}
	return fmt.Sprintf("%s %d %s %s", e.Nom, e.TTL, e.Type, e.Valeur())
}

// String rend le message entier, une ligne par élément.
func (m *Message) String() string {
	var b strings.Builder
	sens := "question"
	if m.Reponse {
		sens = "réponse"
	}
	fmt.Fprintf(&b, "%s %d, %s", sens, m.ID, m.Code)
	for _, d := range []struct {
		actif bool
		nom   string
	}{{m.Autorite, "fait autorité"}, {m.Coupe, "coupée"}, {m.Recursion, "récursion demandée"}, {m.RecursionOK, "récursion possible"}} {
		if d.actif {
			b.WriteString(", " + d.nom)
		}
	}
	b.WriteByte('\n')
	for _, q := range m.Questions {
		fmt.Fprintf(&b, "  question      %s\n", q)
	}
	for _, s := range []struct {
		nom     string
		section []Enregistrement
	}{{"réponse", m.Reponses}, {"autorité", m.Autorites}, {"additionnel", m.Additionnels}} {
		for _, e := range s.section {
			fmt.Fprintf(&b, "  %-13s %s\n", s.nom, e)
		}
	}
	return b.String()
}
