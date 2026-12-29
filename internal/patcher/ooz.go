package patcher

import (
	"context"
	_ "embed"
	"fmt"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// oozWasm is the unmodified WebAssembly module embedded in ooz-wasm 2.0.0
// (GPL-3.0-or-later). Its imports and exports carry minified names:
// imports a.a = emscripten_resize_heap, a.b = emscripten_memcpy_js;
// exports d = constructors, e = malloc, f = free, g = Kraken_Decompress.
//
//go:embed ooz.wasm
var oozWasm []byte

const (
	oozSafeSpace = 64 // the decoder may write slightly past the output size
	wasmPageSize = 65536
)

var (
	oozMu     sync.Mutex // a wasm instance is not safe for concurrent calls
	oozModule = sync.OnceValues(loadOoz)
)

func emscriptenResizeHeap(_ context.Context, m api.Module, size uint32) uint32 {
	current := m.Memory().Size()
	if size <= current {
		return 1
	}
	pages := (size - current + wasmPageSize - 1) / wasmPageSize
	if _, ok := m.Memory().Grow(pages); !ok {
		return 0
	}
	return 1
}

func emscriptenMemcpy(_ context.Context, m api.Module, dest, src, n uint32) {
	data, ok := m.Memory().Read(src, n)
	if !ok || !m.Memory().Write(dest, data) {
		panic("ooz: memcpy out of range")
	}
}

func loadOoz() (api.Module, error) {
	ctx := context.Background()
	runtime := wazero.NewRuntime(ctx)
	_, err := runtime.NewHostModuleBuilder("a").
		NewFunctionBuilder().WithFunc(emscriptenResizeHeap).Export("a").
		NewFunctionBuilder().WithFunc(emscriptenMemcpy).Export("b").
		Instantiate(ctx)
	if err != nil {
		return nil, err
	}
	module, err := runtime.Instantiate(ctx, oozWasm)
	if err != nil {
		return nil, err
	}
	_, err = module.ExportedFunction("d").Call(ctx)
	return module, err
}

// decompressOodle decodes one Oodle block into out, whose length must be the exact decoded size.
func decompressOodle(block, out []byte) error {
	oozMu.Lock()
	defer oozMu.Unlock()
	module, err := oozModule()
	if err != nil {
		return fmt.Errorf("無法載入 Oodle 解碼器：%w", err)
	}
	ctx := context.Background()
	malloc, free := module.ExportedFunction("e"), module.ExportedFunction("f")

	alloc := func(size int) (uint64, error) {
		result, err := malloc.Call(ctx, uint64(size))
		if err != nil {
			return 0, err
		}
		if result[0] == 0 {
			return 0, fmt.Errorf("Oodle 解碼器記憶體不足")
		}
		return result[0], nil
	}
	input, err := alloc(len(block))
	if err != nil {
		return err
	}
	defer free.Call(ctx, input) //nolint:errcheck // only fails if the module is already broken
	output, err := alloc(len(out) + oozSafeSpace)
	if err != nil {
		return err
	}
	defer free.Call(ctx, output) //nolint:errcheck // only fails if the module is already broken

	if !module.Memory().Write(uint32(input), block) {
		return fmt.Errorf("Oodle input outside decoder memory")
	}
	result, err := module.ExportedFunction("g").Call(ctx, input, uint64(len(block)), output, uint64(len(out)))
	if err != nil {
		return err
	}
	if n := int(int32(result[0])); n != len(out) {
		return fmt.Errorf("Oodle decoded %d bytes, expected %d", n, len(out))
	}
	decoded, ok := module.Memory().Read(uint32(output), uint32(len(out)))
	if !ok {
		return fmt.Errorf("Oodle output outside decoder memory")
	}
	copy(out, decoded)
	return nil
}
