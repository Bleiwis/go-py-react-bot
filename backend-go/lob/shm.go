package lob

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ShmLimitLevel matches the memory layout of float64 price + float64 quantity.
type ShmLimitLevel struct {
	Price    float64
	Quantity float64
}

// ShmWriter manages the memory mapped file for a symbol.
type ShmWriter struct {
	file *os.File
	data []byte
}

// NewShmWriter initializes and maps a file-backed shared memory space for the symbol.
func NewShmWriter(symbol string) (*ShmWriter, error) {
	filename := fmt.Sprintf("../ob_shm_%s.dat", symbol)
	file, err := os.OpenFile(filename, os.O_CREATE|os.O_RDWR, 0666)
	if err != nil {
		return nil, err
	}

	size := int64(8 + 8 + 4 + 4 + 3200 + 3200) // 6424 bytes
	if err := file.Truncate(size); err != nil {
		file.Close()
		return nil, err
	}

	data, err := unix.Mmap(int(file.Fd()), 0, int(size), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		file.Close()
		return nil, err
	}

	return &ShmWriter{
		file: file,
		data: data,
	}, nil
}

// Write writes the sequence number, timestamp, count, and levels directly to the memory mapped slice.
func (sw *ShmWriter) Write(seq uint64, tsNs uint64, bids []ShmLimitLevel, asks []ShmLimitLevel) {
	if sw.data == nil {
		return
	}

	// Offset 0: SequenceNumber (uint64)
	*(*uint64)(unsafe.Pointer(&sw.data[0])) = seq
	// Offset 8: TimestampNs (uint64)
	*(*uint64)(unsafe.Pointer(&sw.data[8])) = tsNs
	// Offset 16: BidsCount (int32)
	*(*int32)(unsafe.Pointer(&sw.data[16])) = int32(len(bids))
	// Offset 20: AsksCount (int32)
	*(*int32)(unsafe.Pointer(&sw.data[20])) = int32(len(asks))

	// Offset 24: Bids Array (up to 200 elements, 16 bytes each)
	bidsOffset := 24
	for i := 0; i < len(bids) && i < 200; i++ {
		offset := bidsOffset + i*16
		*(*ShmLimitLevel)(unsafe.Pointer(&sw.data[offset])) = bids[i]
	}

	// Offset 3224: Asks Array (up to 200 elements, 16 bytes each)
	asksOffset := 3224
	for i := 0; i < len(asks) && i < 200; i++ {
		offset := asksOffset + i*16
		*(*ShmLimitLevel)(unsafe.Pointer(&sw.data[offset])) = asks[i]
	}
}

// Close unmaps the slice and closes the backing file.
func (sw *ShmWriter) Close() {
	if sw.data != nil {
		_ = unix.Munmap(sw.data)
		sw.data = nil
	}
	if sw.file != nil {
		_ = sw.file.Close()
		sw.file = nil
	}
}
