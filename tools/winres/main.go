// Command winres writes the Windows resource object that gives e-AmuseLink.exe its icon. The Go linker includes a
// .syso file in the package's directory in the build; this one holds a COFF object with one .rsrc section containing
// the icon (RT_ICON entries and their RT_GROUP_ICON directory), and nothing that depends on when it was made, so the
// same .ico always gives the same bytes.
//
// Usage, from the repository root (see go:generate in main.go):
//
//	go run ./tools/winres -ico e-AmuseLink_icon.ico -o rsrc_windows_amd64.syso
package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"os"
)

const (
	rtIcon      = 3
	rtGroupIcon = 14
	langEnUS    = 0x0409

	imageFileMachineAMD64 = 0x8664
	imageRelAMD64Addr32NB = 3
	sectionCharacteristic = 0x40000040 // initialized data, readable
	symClassStatic        = 3
)

type icoImage struct {
	header [12]byte // width, height, colors, reserved, planes, bit count, bytes in resource
	data   []byte
}

func readIco(path string) ([]icoImage, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < 6 || binary.LittleEndian.Uint16(b[0:]) != 0 || binary.LittleEndian.Uint16(b[2:]) != 1 {
		return nil, errors.New("not an .ico file")
	}
	n := int(binary.LittleEndian.Uint16(b[4:]))
	if n == 0 || len(b) < 6+16*n {
		return nil, errors.New("truncated .ico directory")
	}
	images := make([]icoImage, n)
	for i := range images {
		e := b[6+16*i : 6+16*i+16]
		size := binary.LittleEndian.Uint32(e[8:])
		offset := binary.LittleEndian.Uint32(e[12:])
		if uint64(offset)+uint64(size) > uint64(len(b)) {
			return nil, fmt.Errorf("image %d lies outside the file", i)
		}
		copy(images[i].header[:], e[:12])
		images[i].data = b[offset : offset+size]
	}
	return images, nil
}

type leaf struct {
	typ, id uint32
	data    []byte
}

// section lays out a resource tree of type -> id -> one language -> data, and returns the section bytes and the
// offsets of the data entry fields that need relocating to image-relative addresses.
func section(leaves []leaf) ([]byte, []uint32) {
	// Leaves arrive grouped by type in ascending type and id order, as the resource directory requires.
	var types []uint32
	byType := map[uint32][]leaf{}
	for _, l := range leaves {
		if len(byType[l.typ]) == 0 {
			types = append(types, l.typ)
		}
		byType[l.typ] = append(byType[l.typ], l)
	}

	dirSize := func(entries int) int { return 16 + 8*entries }
	size := dirSize(len(types))
	typeDir := map[uint32]int{}
	for _, t := range types {
		typeDir[t] = size
		size += dirSize(len(byType[t]))
	}
	langDir := make([]int, len(leaves))
	for i := range leaves {
		langDir[i] = size
		size += dirSize(1)
	}
	dataEntry := make([]int, len(leaves))
	for i := range leaves {
		dataEntry[i] = size
		size += 16
	}
	dataAt := make([]int, len(leaves))
	for i, l := range leaves {
		size = (size + 7) &^ 7
		dataAt[i] = size
		size += len(l.data)
	}

	out := make([]byte, size)
	le := binary.LittleEndian
	writeDir := func(at, entries int) { le.PutUint16(out[at+14:], uint16(entries)) }
	writeEntry := func(at int, id uint32, target int, subdir bool) {
		le.PutUint32(out[at:], id)
		v := uint32(target)
		if subdir {
			v |= 0x80000000
		}
		le.PutUint32(out[at+4:], v)
	}

	writeDir(0, len(types))
	index := 0
	for ti, t := range types {
		writeEntry(16+8*ti, t, typeDir[t], true)
		writeDir(typeDir[t], len(byType[t]))
		for li, l := range byType[t] {
			writeEntry(typeDir[t]+16+8*li, l.id, langDir[index], true)
			index++
		}
	}

	var relocs []uint32
	for i, l := range leaves {
		writeDir(langDir[i], 1)
		writeEntry(langDir[i]+16, langEnUS, dataEntry[i], false)
		le.PutUint32(out[dataEntry[i]:], uint32(dataAt[i])) // relocated: section-relative until linked
		le.PutUint32(out[dataEntry[i]+4:], uint32(len(l.data)))
		relocs = append(relocs, uint32(dataEntry[i]))
		copy(out[dataAt[i]:], l.data)
	}
	return out, relocs
}

func coff(data []byte, relocs []uint32) []byte {
	var b bytes.Buffer
	le := binary.LittleEndian
	w := func(v any) { binary.Write(&b, le, v) }

	const headers = 20 + 40
	relocAt := headers + len(data)
	symbolsAt := relocAt + 10*len(relocs)

	// File header
	w(uint16(imageFileMachineAMD64))
	w(uint16(1))         // sections
	w(uint32(0))         // time stamp: none, for reproducible output
	w(uint32(symbolsAt)) // symbol table
	w(uint32(1))         // symbols
	w(uint16(0))         // optional header size
	w(uint16(0))         // characteristics

	// Section header
	b.WriteString(".rsrc\x00\x00\x00")
	w(uint32(0)) // virtual size
	w(uint32(0)) // virtual address
	w(uint32(len(data)))
	w(uint32(headers))
	w(uint32(relocAt))
	w(uint32(0)) // line numbers
	w(uint16(len(relocs)))
	w(uint16(0))
	w(uint32(sectionCharacteristic))

	b.Write(data)

	for _, r := range relocs {
		w(r)
		w(uint32(0)) // symbol 0: the section
		w(uint16(imageRelAMD64Addr32NB))
	}

	// Symbol table: the section symbol the relocations refer to.
	b.WriteString(".rsrc\x00\x00\x00")
	w(uint32(0))
	w(int16(1))
	w(uint16(0))
	w(uint8(symClassStatic))
	w(uint8(0))

	w(uint32(4)) // empty string table
	return b.Bytes()
}

func main() {
	icoPath := flag.String("ico", "", "icon file")
	outPath := flag.String("o", "", "output .syso file")
	flag.Parse()
	if *icoPath == "" || *outPath == "" {
		flag.Usage()
		os.Exit(2)
	}

	images, err := readIco(*icoPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", *icoPath, err)
		os.Exit(1)
	}

	// The group directory is the .ico directory with each image's file offset replaced by its RT_ICON id.
	group := make([]byte, 6, 6+14*len(images))
	binary.LittleEndian.PutUint16(group[2:], 1)
	binary.LittleEndian.PutUint16(group[4:], uint16(len(images)))
	var leaves []leaf
	for i, img := range images {
		group = append(group, img.header[:]...)
		group = binary.LittleEndian.AppendUint16(group, uint16(i+1))
		leaves = append(leaves, leaf{rtIcon, uint32(i + 1), img.data})
	}
	leaves = append(leaves, leaf{rtGroupIcon, 1, group})

	data, relocs := section(leaves)
	if err := os.WriteFile(*outPath, coff(data, relocs), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
