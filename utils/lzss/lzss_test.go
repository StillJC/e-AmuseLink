package lzss

import (
	"bytes"
	"testing"
)

func TestLiteralsAndBackReferences(t *testing.T) {
	// "ab", then 4 bytes from 2 back ("abab"), then 3 from 6 back, starting at the first output byte ("aba"), which
	// must not read as zero.
	in := []byte{0x03, 'a', 'b', 0x00, 0x21, 0x00, 0x60, 0x00, 0x00}
	out, err := Decompress(in, 64)
	if err != nil || string(out) != "ababababa" {
		t.Fatalf("got %q, %v", out, err)
	}
}

func TestBeforeStartIsZero(t *testing.T) {
	out, err := Decompress([]byte{0x01, 'x', 0x00, 0x50, 0x00, 0x00}, 64)
	if err != nil || !bytes.Equal(out, []byte{'x', 0, 0, 0}) {
		t.Fatalf("got %v, %v", out, err)
	}
}

func TestTruncatedInputEnds(t *testing.T) {
	for _, in := range [][]byte{{0x00}, {0x00, 0x12}, {0x01}, {0x01, 'a', 0x00}} {
		if _, err := Decompress(in, 64); err != nil {
			t.Fatalf("%v: %v", in, err)
		}
	}
}

func TestLimit(t *testing.T) {
	if _, err := Decompress([]byte{0xff, 'a', 'b', 'c', 'd', 'e', 'f', 'g', 'h'}, 7); err != ErrTooLarge {
		t.Fatalf("literals: %v", err)
	}
	if _, err := Decompress([]byte{0x01, 'a', 0x00, 0x1f}, 10); err != ErrTooLarge {
		t.Fatalf("back-reference: %v", err)
	}
	if out, err := Decompress([]byte{0x01, 'a', 0x00, 0x1f}, 19); err != nil || len(out) != 19 {
		t.Fatalf("at the limit: %d, %v", len(out), err)
	}
}
