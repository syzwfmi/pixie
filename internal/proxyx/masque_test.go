package proxyx

import (
	"net"
	"testing"
	"time"
)

// newTestTunnel собирает минимальный masqueTunnel: ротация профилей не требует
// ни аккаунта, ни туннеля, только срез профилей и журнал.
func newTestTunnel(n int) *masqueTunnel {
	profiles := make([]masqueProfile, n)
	for i := range profiles {
		profiles[i] = masqueProfile{
			Proto:    "h2",
			Endpoint: &net.TCPAddr{IP: net.IPv4(192, 0, 2, byte(i+1)), Port: 443},
			SNI:      "www.cloudflare.com",
		}
	}
	return &masqueTunnel{
		profiles: profiles,
		blocked:  make([]time.Time, n),
		fails:    make([]int, n),
		logf:     func(string, ...any) {},
	}
}

// Штраф должен удваиваться с каждой неудачей подряд и упираться в потолок,
// иначе наглухо закрытый эндпоинт стоит по 12 с на каждой попытке перебора.
func TestPenalizeEscalates(t *testing.T) {
	tr := newTestTunnel(2)
	want := []time.Duration{
		3 * time.Minute,
		6 * time.Minute,
		12 * time.Minute,
		24 * time.Minute,
		profilePenaltyMax,
		profilePenaltyMax,
	}
	for i, w := range want {
		before := time.Now()
		tr.penalize(0)
		got := tr.blocked[0].Sub(before)
		if got < w || got > w+time.Second {
			t.Fatalf("попытка %d: штраф %v, ожидался %v", i+1, got.Round(time.Second), w)
		}
	}
	if tr.fails[0] != len(want) {
		t.Fatalf("fails=%d, ожидалось %d", tr.fails[0], len(want))
	}
	// Второй профиль не должен пострадать от неудач первого.
	if !tr.blocked[1].IsZero() {
		t.Fatalf("чужой профиль получил штраф: %v", tr.blocked[1])
	}
}

// Успешное подключение снимает штраф и счётчик неудач: следующая неудача снова
// начинается с базовых трёх минут.
func TestClearPenaltyResets(t *testing.T) {
	tr := newTestTunnel(1)
	tr.penalize(0)
	tr.penalize(0)
	tr.clearPenalty(0)
	if !tr.blocked[0].IsZero() || tr.fails[0] != 0 {
		t.Fatalf("штраф не снят: blocked=%v fails=%d", tr.blocked[0], tr.fails[0])
	}
	before := time.Now()
	tr.penalize(0)
	if got := tr.blocked[0].Sub(before); got < profilePenalty || got > profilePenalty+time.Second {
		t.Fatalf("после сброса штраф %v, ожидался %v", got.Round(time.Second), profilePenalty)
	}
}

// fastest пропускает профили под штрафом: возвращаться к закрытому эндпоинту
// «вслепую» нельзя, иначе плановая проверка каждый раз стоит 8–12 с.
func TestFastestSkipsBlocked(t *testing.T) {
	tr := newTestTunnel(3)
	if got, ok := tr.fastest(); !ok || got != 0 {
		t.Fatalf("fastest=%d,%v, ожидался 0,true", got, ok)
	}
	tr.penalize(0)
	if got, ok := tr.fastest(); !ok || got != 1 {
		t.Fatalf("fastest=%d,%v, ожидался 1,true", got, ok)
	}
	tr.penalize(1)
	tr.penalize(2)
	if _, ok := tr.fastest(); ok {
		t.Fatal("все профили под штрафом, fastest должен вернуть false")
	}
}
