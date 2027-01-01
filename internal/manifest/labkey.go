package manifest

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
)

// LabSwitchHostKeySeed is the seed of the virtual site's SSH host key for a switch: a hash of
// a fixed text and the switch's name. The seed is public (it is this source), so anyone can
// derive the private key. A lab key therefore proves only that a design means the virtual
// site; it proves nothing about who answers on a network an attacker controls. reef apply
// treats a switch as the virtual site's only when its mgmt address is also inside
// 10.99.0.0/16.
func LabSwitchHostKeySeed(name string) []byte {
	h := sha256.Sum256([]byte("reef-lab switch ssh host key, public seed, v1: " + name))
	return h[:]
}

// LabSwitchHostKey is the public half of a lab switch's host key as a design pins it:
// "ssh-ed25519 <base64>".
func LabSwitchHostKey(name string) string {
	pub := ed25519.NewKeyFromSeed(LabSwitchHostKeySeed(name)).Public().(ed25519.PublicKey)
	var blob []byte
	for _, part := range [][]byte{[]byte("ssh-ed25519"), pub} {
		blob = binary.BigEndian.AppendUint32(blob, uint32(len(part)))
		blob = append(blob, part...)
	}
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob)
}
