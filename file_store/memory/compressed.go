package memory

import (
	"context"
	"io"
	"os"

	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/file_store/api"
	"www.velocidex.com/golang/velociraptor/utils"
	"www.velocidex.com/golang/velociraptor/utils/allocs"
)

type CompressedMemoryReader struct {
	chunkIndex *api.ChunkIndex
	reader     api.FileReader
	offset     int64
}

func (self *CompressedMemoryReader) readPartial(buf []byte) (int, error) {
	chunk, err := self.chunkIndex.GetChunkForFileOffset(self.offset)
	if err != nil {
		return 0, io.EOF
	}

	compressed, err := allocs.MakeByteSlice(
		int(chunk.CompressedLength), constants.MAX_MEMORY_LARGE)
	if err != nil {
		return 0, err
	}
	_, err = self.reader.Seek(chunk.ChunkOffset, io.SeekStart)
	if err != nil {
		return 0, err
	}

	n, err := self.reader.Read(compressed)
	if err != nil || int64(n) != chunk.CompressedLength {
		return 0, io.EOF
	}

	uncompressed_length := chunk.UncompressedLength
	if uncompressed_length > constants.MAX_MEMORY {
		uncompressed_length = constants.MAX_MEMORY
	}

	uncompressed, err := utils.UncompressWithLimit(
		context.Background(), compressed, uncompressed_length)
	if err != nil {
		return 0, io.EOF
	}

	offset_within_chunk := int(self.offset - chunk.FileOffset)
	to_read := len(uncompressed) - int(offset_within_chunk)
	if to_read > len(buf) {
		to_read = len(buf)
	}

	for i := 0; i < to_read; i++ {
		buf[i] = uncompressed[i+offset_within_chunk]
	}

	return to_read, nil
}

func (self *CompressedMemoryReader) Read(buf []byte) (n int, err error) {
	defer api.InstrumentWithDelay("read", "MemoryReader", nil)()

	if self.offset > self.chunkIndex.FileSize() {
		return 0, io.EOF
	}

	offset := 0
	for {
		if offset >= len(buf) || offset < 0 {
			break
		}

		n, err = self.readPartial(buf[offset:])
		if err != nil || n == 0 {
			break
		}

		offset += n
		self.offset += int64(n)
	}

	if offset <= 0 {
		return 0, io.EOF
	}

	return offset, err
}

func (self *CompressedMemoryReader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case os.SEEK_SET:
		self.offset = offset
		return offset, nil

	case os.SEEK_CUR:
		return int64(self.offset), nil

	case os.SEEK_END:
		self.offset = self.chunkIndex.FileSize() + offset
	}
	return self.offset, nil
}

func (self *CompressedMemoryReader) Stat() (api.FileInfo, error) {
	defer api.InstrumentWithDelay("stat", "MemoryReader", nil)()

	res, err := self.reader.Stat()
	if err != nil {
		return nil, err
	}

	return &SizeWrapper{
		FileInfo: res,
		size:     self.chunkIndex.FileSize(),
	}, nil
}

func (self *CompressedMemoryReader) Close() error {
	return nil
}

type SizeWrapper struct {
	api.FileInfo
	size int64
}

func (self *SizeWrapper) Size() int64 {
	return self.size
}
