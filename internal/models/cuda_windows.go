package models

import "fmt"

// Встроенный комплект CUDA содержит библиотеки Linux.
func libraryAvailable(string) bool { return false }

func LoadCUDNN(string) (func(), error) {
	return nil, fmt.Errorf("%w: встроенный комплект CUDA предназначен для Linux x86-64", ErrDeviceUnavailable)
}
