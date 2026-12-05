package main

import (
	"context"
	"fmt"
	"os"

	"dispatch-dub/internal/models"
)

func main() {
	root, err := models.Speech(context.Background(), false)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("Файлы для озвучки проверены:", root)
}
