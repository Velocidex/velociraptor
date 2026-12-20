package tools

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"debug/macho"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
)

// Writing the config into a Mach-O binary changes pages its code
// signature covers. Apple Silicon Macs kill a process when it touches
// such a page, so the repacked binary dies as soon as it reads its
// config. Go's linker signs every darwin/arm64 binary ad hoc, so this
// is the usual case.
//
// An ad hoc signature is a hash of each page, with no key, so it can
// be brought up to date here, without Apple's tools, and on any OS.
// A signature from a Developer ID can't: the CMS blob signs the code
// directory, so its hashes can't change without Apple's key.

const (
	lcCodeSignature = 0x1d

	csMagicEmbeddedSignature = 0xfade0cc0
	csMagicCodeDirectory     = 0xfade0c02
	csMagicBlobWrapper       = 0xfade0b01

	csSlotCodeDirectory  = 0
	csSlotAlternateFirst = 0x1000
	csSlotAlternateLast  = 0x1004
	csSlotSignature      = 0x10000

	csHashSHA1            = 1
	csHashSHA256          = 2
	csHashSHA256Truncated = 3 // the first 20 bytes
	csHashSHA384          = 4

	// The blob wrapper of an ad hoc signature holds nothing but its
	// own 8 byte header.
	emptyBlobWrapperSize = 8
)

var errDeveloperIDSigned = errors.New(
	"the binary is signed with a Developer ID, which repacking invalidates")

// ResignMachO updates the page hashes of an ad hoc signed Mach-O
// binary, or of each slice of a universal binary, in place. It
// returns false for a file that isn't Mach-O or has no signature.
func ResignMachO(data []byte) (bool, error) {
	if len(data) < 4 {
		return false, nil
	}

	// A universal binary: one Mach-O file per architecture.
	if binary.BigEndian.Uint32(data) == macho.MagicFat {
		fat, err := macho.NewFatFile(bytes.NewReader(data))
		if err != nil {
			return false, err
		}
		defer fat.Close()

		signed := false
		for _, arch := range fat.Arches {
			end := uint64(arch.Offset) + uint64(arch.Size)
			if end > uint64(len(data)) {
				return false, fmt.Errorf("universal binary: slice past the end of the file")
			}
			ok, err := resignThin(data[arch.Offset:end])
			if err != nil {
				return false, err
			}
			signed = signed || ok
		}
		return signed, nil
	}

	return resignThin(data)
}

func resignThin(data []byte) (bool, error) {
	f, err := macho.NewFile(bytes.NewReader(data))
	if err != nil {
		// Not a Mach-O file.
		return false, nil
	}
	defer f.Close()

	for _, load := range f.Loads {
		raw := load.Raw()
		if len(raw) < 16 || f.ByteOrder.Uint32(raw) != lcCodeSignature {
			continue
		}
		offset := uint64(f.ByteOrder.Uint32(raw[8:]))
		size := uint64(f.ByteOrder.Uint32(raw[12:]))
		if offset+size > uint64(len(data)) {
			return false, fmt.Errorf("code signature past the end of the file")
		}
		return true, resignBlob(data, data[offset:offset+size])
	}
	return false, nil
}

// resignBlob rewrites the code hashes of every code directory in the
// embedded signature sig, from the pages of data. Blobs are big
// endian whatever the architecture.
func resignBlob(data, sig []byte) error {
	be := binary.BigEndian
	if len(sig) < 12 || be.Uint32(sig) != csMagicEmbeddedSignature {
		return fmt.Errorf("code signature: not an embedded signature")
	}
	count := uint64(be.Uint32(sig[8:]))
	if 12+count*8 > uint64(len(sig)) {
		return fmt.Errorf("code signature: index past its end")
	}

	directories := 0
	for i := uint64(0); i < count; i++ {
		entry := sig[12+i*8:]
		slot := be.Uint32(entry)
		offset := uint64(be.Uint32(entry[4:]))
		if offset+8 > uint64(len(sig)) {
			return fmt.Errorf("code signature: blob past its end")
		}
		blob := sig[offset:]

		switch {
		case slot == csSlotSignature:
			if be.Uint32(blob) == csMagicBlobWrapper &&
				be.Uint32(blob[4:]) > emptyBlobWrapperSize {
				return errDeveloperIDSigned
			}

		case slot == csSlotCodeDirectory ||
			slot >= csSlotAlternateFirst && slot <= csSlotAlternateLast:
			err := rehashCodeDirectory(data, blob)
			if err != nil {
				return err
			}
			directories++
		}
	}
	if directories == 0 {
		return fmt.Errorf("code signature: no code directory")
	}
	return nil
}

// The fields of a CodeDirectory used here, from cs_blobs.h in the
// macOS kernel sources.
const (
	cdLength      = 4
	cdHashOffset  = 16
	cdNCodeSlots  = 28
	cdCodeLimit   = 32
	cdHashSize    = 36
	cdHashType    = 37
	cdPageSize    = 39
	cdMinimumSize = 40
)

func rehashCodeDirectory(data, cd []byte) error {
	be := binary.BigEndian
	if len(cd) < cdMinimumSize || be.Uint32(cd) != csMagicCodeDirectory {
		return fmt.Errorf("code signature: not a code directory")
	}
	length := uint64(be.Uint32(cd[cdLength:]))
	if length > uint64(len(cd)) {
		return fmt.Errorf("code signature: code directory past its end")
	}
	cd = cd[:length]

	hash_offset := uint64(be.Uint32(cd[cdHashOffset:]))
	slots := uint64(be.Uint32(cd[cdNCodeSlots:]))
	limit := uint64(be.Uint32(cd[cdCodeLimit:]))
	hash_size := uint64(cd[cdHashSize])
	page_shift := cd[cdPageSize]

	var new_hash func() hash.Hash
	switch cd[cdHashType] {
	case csHashSHA256, csHashSHA256Truncated:
		new_hash = sha256.New
	case csHashSHA384:
		new_hash = sha512.New384
	case csHashSHA1:
		new_hash = sha1.New
	default:
		return fmt.Errorf("code signature: unknown hash type %v", cd[cdHashType])
	}

	// A zero codeLimit means a 64 bit one, for files past 4GB.
	if limit == 0 {
		return fmt.Errorf("code signature: no code limit")
	}
	if page_shift == 0 || page_shift > 30 {
		return fmt.Errorf("code signature: page size 2^%v", page_shift)
	}
	page_size := uint64(1) << page_shift

	if limit > uint64(len(data)) ||
		slots != (limit+page_size-1)/page_size ||
		hash_offset+slots*hash_size > length ||
		hash_size > uint64(new_hash().Size()) {
		return fmt.Errorf("code signature: code directory doesn't match the file")
	}

	h := new_hash()
	for i := uint64(0); i < slots; i++ {
		start := i * page_size
		end := start + page_size
		if end > limit {
			end = limit
		}
		h.Reset()
		h.Write(data[start:end])
		sum := h.Sum(nil)
		copy(cd[hash_offset+i*hash_size:hash_offset+(i+1)*hash_size], sum[:hash_size])
	}
	return nil
}
