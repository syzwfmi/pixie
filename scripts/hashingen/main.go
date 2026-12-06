package main

import (
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

func main() {
	cands := []string{"testpass\x00", "testpass"}
	for _, c := range cands {
		h, _ := bcrypt.GenerateFromPassword([]byte(c), 10)
		fmt.Printf("%q -> %s\n", c, h)
	}
}
