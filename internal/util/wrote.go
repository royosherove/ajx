package util

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// Which files this process wrote: `git checkout` and others can put a file of the same name in the place of one, and only who
// wrote it tells them apart. A file is known by its number on the disk, with its size and time, as a number is given again. The
// Python CLI does the same (util.wrote).
var written sync.Map // [2]uint64{device, number} -> [2]int64{size, time}; {-1, 0} while it can still grow

func fileNumber(info os.FileInfo) (n [2]uint64) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		n = [2]uint64{uint64(st.Dev), uint64(st.Ino)}
	}
	return n
}

// Wrote notes that ajx wrote what stands at path now. grows: a command goes on writing into it.
func Wrote(path string, grows bool) {
	if info, err := os.Lstat(path); err == nil {
		is := [2]int64{info.Size(), info.ModTime().UnixNano()}
		if grows {
			is = [2]int64{-1, 0}
		}
		written.Store(fileNumber(info), is)
	}
}

// printedAll: the command ended, so these do not grow any more. Else a file that gets the number of one that is gone counts as ajx's.
func printedAll(files ...*os.File) {
	for _, f := range files {
		if info, err := f.Stat(); err == nil {
			written.Store(fileNumber(info), [2]int64{info.Size(), info.ModTime().UnixNano()})
		}
	}
}

// WroteIt: this process wrote that file.
func WroteIt(info os.FileInfo) bool {
	is, ok := written.Load(fileNumber(info))
	return ok && (is == [2]int64{-1, 0} || is == [2]int64{info.Size(), info.ModTime().UnixNano()})
}

// othersFirst comes before ajx writes over what stands at path: when it did not write that, another project can have come there, whose files go aside first.
func othersFirst(path string) {
	if info, err := os.Lstat(path); err == nil && !WroteIt(info) {
		outputsAt(filepath.Dir(path))
	}
}

// WriteFile is os.WriteFile for a file of an attempt.
func WriteFile(path string, data []byte, mode os.FileMode) error {
	othersFirst(path)
	err := os.WriteFile(path, data, mode)
	Wrote(path, false)
	return err
}

// Outputs has for the folder of an attempt at work what to do when a command began to print into a file there, and when it ended:
// before ajx reads that file. And when its launch record was written, and before it writes over a file that is not its own.
var Outputs sync.Map // folder -> func()

func outputsAt(folder string) {
	if look, ok := Outputs.Load(folder); ok {
		look.(func())()
	}
}
