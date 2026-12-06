package models

/*
#cgo linux LDFLAGS: -ldl
#include <stdlib.h>
#include <dlfcn.h>
*/
import "C"

import (
	"context"
	"fmt"
	"path/filepath"
	"unsafe"
)

func cudaFile(name, hash string) artifact {
	return artifact{"runtime-cuda/" + name, "runtimes/linux-x64/native/" + name, hash}
}

var cudaRuntime = bundle{
	"https://api.nuget.org/v3-flatcontainer/microsoft.ml.onnxruntime.gpu.linux/1.32.0/microsoft.ml.onnxruntime.gpu.linux.1.32.0.nupkg",
	[]artifact{
		cudaFile("libonnxruntime.so", "36127776a276532a7b5c9470a603fdcf08afc7cd7db22b7d4622d52b815b751b"),
		cudaFile("libonnxruntime_providers_cuda.so", "2b43d6c403f711c13a9403f54bd6c9682fed5dd652ca411a1d9c2ae28e264426"),
		cudaFile("libonnxruntime_providers_shared.so", "556fcbdd79f47d11a4efd24d6927a2603848bd89e52d7fd8f05a6963b055f5c4"),
	},
}

func libraryHandle(path string) unsafe.Pointer {
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	return C.dlopen(name, C.RTLD_LAZY|C.RTLD_LOCAL)
}

func libraryAvailable(name string) bool {
	handle := libraryHandle(name)
	if handle == nil {
		return false
	}
	C.dlclose(handle)
	return true
}

func CUDAInstalled() bool {
	for _, name := range []string{"libcudart.so.13", "libcublas.so.13", "libcurand.so.10", "libnvrtc.so.13"} {
		if !libraryAvailable(name) {
			return false
		}
	}
	return true
}

func runtimeFor(ctx context.Context) bundle {
	if DeviceFrom(ctx) == GPU {
		return cudaRuntime
	}
	return runtimeBundle
}

func RuntimePath(ctx context.Context, root string) string {
	return filepath.Join(root, runtimeFor(ctx).files[0].path)
}

const cudnnLib = "libcudnn.so.9"

// Библиотека должна оставаться загруженной, пока работают сессии CUDA.
func LoadCUDNN(root string) (func(), error) {
	handle := libraryHandle(cudnnLib)
	if handle == nil {
		handle = libraryHandle(filepath.Join(root, "runtime-cuda", cudnnLib))
	}
	if handle == nil {
		return nil, fmt.Errorf("%w: не удалось загрузить cuDNN 9 для CUDA 13", ErrDeviceUnavailable)
	}
	return func() { C.dlclose(handle) }, nil
}

func cudnnFile(name, hash string) artifact {
	return artifact{"runtime-cuda/" + name, "nvidia/cudnn/lib/" + name, hash}
}

var cudnnBundle = bundle{
	"https://files.pythonhosted.org/packages/ac/1b/ea72dd62f26ce3e0a7870b85148b75a5987507629b712deebeb87f7cce9a/nvidia_cudnn_cu13-9.26.0.51-py3-none-manylinux_2_27_x86_64.whl",
	[]artifact{
		cudnnFile("libcudnn.so.9", "08308aa4767b3395766de5884e97d404012efc2bd573c2c799f46161d2aded8a"),
		cudnnFile("libcudnn_adv.so.9", "dead427901fb258e9b49616a28d9e632846c15e55dc16368350aadcc1d85d20a"),
		cudnnFile("libcudnn_cnn.so.9", "538f1747d3afb26855a5298d222bf6e5f64c5eed4f6646da7bdc12030dcf8c8a"),
		cudnnFile("libcudnn_engines_precompiled.so.9", "344abee9c22d35adb59b7877a8eba61e6c42370363e92e15a7dde10b277dae77"),
		cudnnFile("libcudnn_engines_runtime_compiled.so.9", "27a76a3c510cc3d3f7374b9a432257774a7aef980ed203e5529e08ec1e477254"),
		cudnnFile("libcudnn_engines_tensor_ir.so.9", "30f2309519f08b8870b95791a0fa97d834dac6b9875f21a8dc96df35bb2762ea"),
		cudnnFile("libcudnn_ext.so.9", "1f438cb2944c2c554ca22708596c5812fbb5cb91206a94987473997668e6d142"),
		cudnnFile("libcudnn_graph.so.9", "ecf218feb8b5f891df654fb5500523b1ca2bc5602ce5c4e47392a55823815bd3"),
		cudnnFile("libcudnn_heuristic.so.9", "70df8fcfbe225cf55b54c3702bf33ff66f7e0a706c76c20bac3ff162df0b1423"),
		cudnnFile("libcudnn_ops.so.9", "35b35884301acd3a9fb11ae7edeb00b81c09917e8bc578a622b21341764f90a8"),
	},
}
