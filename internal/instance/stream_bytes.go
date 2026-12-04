package instance

import (
	"fmt"

	"github.com/wago-org/component-model/internal/abi"
	"github.com/wago-org/component-model/internal/binary"
)

func requireByteStream(stream *sharedStream) {
	if element, ok := stream.elem.(binary.PrimitiveDesc); !ok || element.Prim != "u8" {
		panic(fmt.Errorf("component: byte transfer requires stream<u8>"))
	}
}

type byteBuffer struct {
	data     []byte
	progress uint32
}

func newByteBuffer(data []byte) *byteBuffer {
	if len(data) > maxBufferLen {
		panic(fmt.Errorf("component: byte transfer exceeds the stream buffer limit"))
	}
	return &byteBuffer{data: data}
}

func (b *byteBuffer) remain() uint32     { return uint32(len(b.data)) - b.progress }
func (b *byteBuffer) isZeroLength() bool { return len(b.data) == 0 }
func (b *byteBuffer) progressed() uint32 { return b.progress }

func (b *byteBuffer) read(n uint32) ([]abi.Value, error) {
	values := make([]abi.Value, n)
	for i, v := range b.data[b.progress : b.progress+n] {
		values[i] = uint32(v)
	}
	b.progress += n
	return values, nil
}

func (b *byteBuffer) write(values []abi.Value) error {
	for _, value := range values {
		v, ok := value.(uint32)
		if !ok || v > 255 {
			return fmt.Errorf("component: unexpected stream<u8> element %v", value)
		}
		b.data[b.progress] = byte(v)
		b.progress++
	}
	return nil
}

func copyStreamBytes(guest *guestBuffer, host *byteBuffer, n uint32, toGuest bool) error {
	if n == 0 {
		return nil
	}
	if guest.elemSz != 1 {
		return fmt.Errorf("component: byte transfer requires one-byte elements")
	}
	mem, ok := memoryBytesOf(guest.memMod)
	if !ok || uint64(guest.ptr)+uint64(n) > uint64(len(mem)) {
		return fmt.Errorf("component: byte transfer is outside guest memory")
	}
	guestBytes := mem[guest.ptr : guest.ptr+n]
	hostBytes := host.data[host.progress : host.progress+n]
	if toGuest {
		copy(guestBytes, hostBytes)
	} else {
		copy(hostBytes, guestBytes)
	}
	guest.ptr += n
	guest.progress += n
	host.progress += n
	return nil
}
