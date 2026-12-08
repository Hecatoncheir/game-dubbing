package platform

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

func ExchangeDirs(a, b string) error {
	return fmt.Errorf("атомарная замена установленного каталога моделей в Windows: %w", errors.ErrUnsupported)
}

func RenameNew(a, b string) error {
	from, err := windows.UTF16PtrFromString(a)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(b)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, 0)
}
