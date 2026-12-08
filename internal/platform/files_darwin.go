package platform

import "golang.org/x/sys/unix"

func ExchangeDirs(a, b string) error {
	return unix.RenamexNp(a, b, unix.RENAME_SWAP)
}

func RenameNew(a, b string) error {
	return unix.RenamexNp(a, b, unix.RENAME_EXCL)
}
