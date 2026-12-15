package lzss

import "errors"

var ErrTooLarge = errors.New("lzss: decompressed data exceeds the limit")

// Decompress unpacks Konami's LZ77: a flag byte, then eight items, each either a literal byte (flag bit set) or two
// bytes holding a 12-bit distance back into the output and a 4-bit length less 3. A distance of 0 ends the data, and
// a distance reaching before the output's start copies zeros. The output may not exceed limit bytes.
func Decompress(input []byte, limit int) ([]byte, error) {
	output := []byte{}
	offset := 0

	for offset < len(input) {
		flag := input[offset]
		offset += 1

		for bit := range 8 {
			if offset >= len(input) {
				return output, nil
			}

			if (flag & (1 << bit)) != 0 {
				if len(output) >= limit {
					return nil, ErrTooLarge
				}
				output = append(output, input[offset])
				offset += 1
				continue
			}

			// A lone byte left over cannot be an item: the data ends there.
			if offset+1 >= len(input) {
				return output, nil
			}

			lookback_flag := (int(input[offset]) << 8) | int(input[offset+1])
			offset += 2

			lookback_length := int(lookback_flag&0xf) + 3
			lookback_offset := int(lookback_flag >> 4)

			if lookback_offset == 0 {
				return output, nil
			}

			if len(output)+lookback_length > limit {
				return nil, ErrTooLarge
			}

			for range lookback_length {
				loffset := len(output) - lookback_offset
				if loffset < 0 {
					output = append(output, 0)
				} else {
					output = append(output, output[loffset])
				}
			}
		}
	}

	return output, nil
}
