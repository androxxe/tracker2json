package gt06

// crcTable is the CRC-ITU (CRC-16/X-25) lookup table from the Concox protocol
// appendix. Precomputing it keeps frame validation off the bit-serial path.
var crcTable = func() [256]uint16 {
	var table [256]uint16
	for i := range table {
		crc := uint16(i)
		for range 8 {
			if crc&1 != 0 {
				crc = (crc >> 1) ^ 0x8408
			} else {
				crc >>= 1
			}
		}
		table[i] = crc
	}
	return table
}()

// CRC16 computes the CRC-ITU checksum used by GT06 frames.
//
// It is the reflected CRC-16/X-25 variant: polynomial 0x1021, initial value
// 0xFFFF, reflected input/output, final XOR 0xFFFF. The frame CRC covers the
// length field through the serial number.
func CRC16(data []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range data {
		crc = (crc >> 8) ^ crcTable[(crc^uint16(b))&0xFF]
	}
	return ^crc
}
