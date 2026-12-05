package host

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"
)

// Runner держит блокирующие сервисы: каждый в своей горутине, с перезапуском
// через 2 с и с превращением паники в строку лога вместо падения демона.
type Runner struct {
	ctx  context.Context
	logf func(string) *log.Logger
	wg   sync.WaitGroup
}

func NewRunner(ctx context.Context, logf func(string) *log.Logger) *Runner {
	return &Runner{ctx: ctx, logf: logf}
}

// Start запускает fn под именем name. Возврат из fn — это «сервис упал»:
// через 2 с будет новая попытка, пока не отменён ctx.
func (r *Runner) Start(name string, fn func() error) {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		l := r.logf(name)
		for {
			l.Printf("starting")
			began := time.Now()
			err := func() (err error) {
				defer func() {
					if p := recover(); p != nil {
						err = fmt.Errorf("panic: %v", p)
					}
				}()
				return fn()
			}()
			l.Printf("stopped after %s: %v", time.Since(began).Round(time.Second), err)
			select {
			case <-r.ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}()
}

// Wait ждёт остановки всех сервисов не дольше d: зависший сервис не должен
// задерживать выход по сигналу.
func (r *Runner) Wait(d time.Duration) {
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		log.Printf("shutdown timeout, exiting anyway")
	}
}
