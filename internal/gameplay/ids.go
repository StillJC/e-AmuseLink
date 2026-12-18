package gameplay

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"strconv"
)

// Player identifiers in addresses.
//
// A page links to a player with an opaque identifier: one AES block, encrypted with a key made when the process
// starts, holding the database generation, the game, the profile's rowid and a keyed hash of its card ID (or GD ID).
// Resolving one is a single rowid lookup, and is refused when any part does not match: an identifier from another
// process, from before a restore or another change of database (generation), for another game, or for a row that
// now holds another player (the hash). Card IDs and rowids never appear in addresses or pages, and an identifier
// cannot be made or changed without the key.

type ids struct {
	block cipher.Block
	mac   []byte
}

func newIDs() *ids {
	key := make([]byte, 16+32)
	if _, err := rand.Read(key); err != nil {
		panic("gameplay: no random numbers for player identifiers: " + err.Error())
	}
	b, err := aes.NewCipher(key[:16])
	if err != nil {
		panic(err)
	}
	return &ids{block: b, mac: key[16:]}
}

const idMagic = 0xA7

// check is the keyed hash of a player's identity within a game.
func (k *ids) check(game int, ident string) uint32 {
	m := hmac.New(sha256.New, k.mac)
	m.Write([]byte{byte(game)})
	m.Write([]byte(ident))
	return binary.BigEndian.Uint32(m.Sum(nil))
}

// encode returns the identifier of the profile at rowid, whose identity is ident, in game, in generation.
func (k *ids) encode(generation uint64, game int, rowid int64, ident string) string {
	var p [16]byte
	binary.BigEndian.PutUint32(p[0:4], uint32(generation))
	p[4] = byte(game)
	// 48 bits of rowid: SQLite assigns rowids from 1 upward, so a profile table would need 2^48 rows to exceed it.
	p[5], p[6], p[7], p[8], p[9], p[10] = byte(rowid>>40), byte(rowid>>32), byte(rowid>>24), byte(rowid>>16), byte(rowid>>8), byte(rowid)
	binary.BigEndian.PutUint32(p[11:15], k.check(game, ident))
	p[15] = idMagic
	var c [16]byte
	k.block.Encrypt(c[:], p[:])
	return base64.RawURLEncoding.EncodeToString(c[:])
}

type playerRef struct {
	game  int
	rowid int64
	check uint32
}

// decode reads an identifier made in generation. ok is false for anything else.
func (k *ids) decode(generation uint64, s string) (playerRef, bool) {
	if len(s) != 22 {
		return playerRef{}, false
	}
	c, err := base64.RawURLEncoding.Strict().DecodeString(s) // one spelling per identifier
	if err != nil || len(c) != 16 {
		return playerRef{}, false
	}
	var p [16]byte
	k.block.Decrypt(p[:], c)
	if p[15] != idMagic || binary.BigEndian.Uint32(p[0:4]) != uint32(generation) {
		return playerRef{}, false
	}
	game := int(p[4])
	if game >= len(Games) || !Games[game].HasProfiles() {
		return playerRef{}, false
	}
	rowid := int64(p[5])<<40 | int64(p[6])<<32 | int64(p[7])<<24 | int64(p[8])<<16 | int64(p[9])<<8 | int64(p[10])
	return playerRef{game: game, rowid: rowid, check: binary.BigEndian.Uint32(p[11:15])}, rowid > 0
}

// identString is the identity a profile's check covers: its card ID or GD ID as text.
func identString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case int64:
		return strconv.FormatInt(x, 10)
	case []byte:
		return string(x)
	}
	return ""
}

// maskCard shows the last four characters of a card ID, enough to tell same-named players apart.
func maskCard(card string) string {
	if len(card) < 8 {
		return "••••"
	}
	return "••••" + card[len(card)-4:]
}
