package panel

import (
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// run — запуск внешней утилиты с таймаутом и объединённым выводом. Общая часть
// для всех платформ: на iOS так зовётся launchctl (их пути ищет tool в
// servicectl_darwin.go).
func run(timeout time.Duration, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &out
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		return "", err
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return out.String(), err
	case <-time.After(timeout):
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
		return out.String(), fmt.Errorf("%s: timeout %s", name, timeout)
	}
}
