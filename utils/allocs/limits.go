package allocs

import (
	"unsafe"

	"www.velocidex.com/golang/velociraptor/utils"
)

// Allocates memory with 8 byte alignment
func AllocateAlignedBuff(length int) []byte {
	buffer := make([]byte, length+8)
	offset := int(uintptr(unsafe.Pointer(&buffer[0])) & uintptr(0xF))

	return buffer[offset:]
}

func AllocUint64(length, max_length int) ([]uint64, error) {
	if length*8 > max_length {
		return nil, utils.MemoryError
	}

	return make([]uint64, length), nil
}

func AllocUint16(length, max_length int) ([]uint16, error) {
	if length*2 > max_length {
		return nil, utils.MemoryError
	}

	return make([]uint16, length), nil
}

// A guarded make() which does not panic on invalid input.
func MakeByteSlice(length int, max_length int) ([]byte, error) {
	if length < 0 || length > max_length {
		return nil, utils.MemoryError
	}

	return make([]byte, length), nil
}
