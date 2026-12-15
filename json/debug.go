package json

import (
	"fmt"
	"os"
	"sync/atomic"
)

func Debug(v interface{}) {
	fmt.Println(MustStringIndent(v))
}

func Dump(v interface{}) {
	fmt.Println(MustStringIndent(v))
}

var g_idx uint64

const (
	TRUCATE_FILE_FLAGS = os.O_RDWR | os.O_CREATE | os.O_TRUNC
	DEFAULT_PERMISSION = 0600
)

// Write each message into its own file.
func TraceMessage(filename string, message interface{}) {
	idx := atomic.AddUint64(&g_idx, 1)
	file, err := os.OpenFile(fmt.Sprintf("%s_%v.json", filename, idx),
		TRUCATE_FILE_FLAGS, DEFAULT_PERMISSION)
	if err != nil {
		panic(err)
	}
	_, _ = file.Write(MustMarshalIndent(message))
	file.Close()
}
