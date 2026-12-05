//go:build windows

// Заглушка: супервизор использует группы процессов и unix-сокеты, которых на
// Windows нет. Бинарник собирается только под Android/Linux — этот файл нужен,
// чтобы `go build ./...` и `go vet ./...` не падали на рабочей Windows-машине.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "pixie-supervisor: только для Android/Linux")
	os.Exit(1)
}
