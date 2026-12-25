// EDNS (RFC 6891) : l'extension qui permet des réponses UDP de plus de 512 octets. Elle voyage dans un faux
// enregistrement, OPT, rangé dans les additionnels : sa « classe » est la taille acceptée, son « TTL » des drapeaux.
package message

// TailleUDP est la taille UDP que racine annonce et accepte. 1232 octets passent sur presque tous les réseaux sans que
// le paquet soit coupé en morceaux ; un paquet en morceaux se perd plus souvent et se falsifie plus facilement.
const TailleUDP = 1232

// AjouterEDNS annonce TailleUDP.
func (m *Message) AjouterEDNS() {
	m.Additionnels = append(m.Additionnels, Enregistrement{Nom: Racine, Type: TypeOPT, Classe: TailleUDP})
}

// EDNS rend la taille UDP annoncée par l'autre côté, et si le message contient bien un OPT.
func (m *Message) EDNS() (taille int, ok bool) {
	for _, e := range m.Additionnels {
		if e.Type == TypeOPT {
			return max(int(e.Classe), 512), true // moins de 512 se lit 512 (RFC 6891 § 6.2.3)
		}
	}
	return 512, false
}
