package main

import (
	"context"
	"fmt"
	"os"

	"game-dubbing/internal/models"
)

func main() {
	ctx := context.Background()
	root, err := models.OpenVoice(ctx)
	if err == nil {
		_, err = models.Accent(ctx)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("Файлы для озвучки проверены:", root)
}
