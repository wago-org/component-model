package instance

import (
	"testing"

	"github.com/wago-org/component-model/internal/binary"
)

func TestStreamFutureLayoutCacheReusesResolvedElement(t *testing.T) {
	elementIndex := uint32(1)
	comp := &binary.Component{Types: []binary.Type{
		{Descriptor: binary.StreamDesc{Element: &binary.TypeRef{TypeIndex: &elementIndex}}},
		{Descriptor: binary.PrimitiveDesc{Prim: "u32"}},
		{Descriptor: binary.FutureDesc{}},
	}}
	var cache streamFutureLayoutCache
	calls := 0
	resolve := func(index uint32) binary.TypeDesc {
		calls++
		return typeResolver(comp)(index)
	}
	for range 2 {
		layout, err := cache.layout(comp, resolve, false, 0)
		if err != nil || layout.element != comp.Types[1].Descriptor || layout.size != 4 || layout.alignment != 4 || !layout.numeric {
			t.Fatalf("stream layout = %+v, %v", layout, err)
		}
	}
	if calls != 1 {
		t.Fatalf("element resolutions = %d, want 1", calls)
	}
	if _, err := cache.layout(comp, resolve, true, 0); err == nil {
		t.Fatal("future lookup reused a cached stream layout")
	}
	layout, err := cache.layout(comp, resolve, true, 2)
	if err != nil || layout.element != nil || layout.size != 0 || layout.alignment != 0 || !layout.numeric {
		t.Fatalf("bare future layout = %+v, %v", layout, err)
	}
}
