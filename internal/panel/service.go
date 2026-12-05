package panel

import "time"

// ServiceController — то, чем панель управляет юнитами. На iOS это launchd
// (launchctl print/kickstart/bootstrap), на Android — супервизор pixie, который
// общается с панелью по unix-сокету.
//
// Интерфейс появился потому, что панель не должна владеть процессами: рестарт
// панели не рвёт туннели, а на Android своих init-сервисов в модуле быть не
// может (init читает .rc раньше, чем виден оверлей модуля). Поэтому панель
// только просит «запусти/останови/перезапусти», а кто именно это исполняет —
// решает платформа.
type ServiceController interface {
	// Status отдаёт состояние юнита. Ошибка — это не «упал», а «не смог
	// спросить»: панель покажет её в карточке, но остальной статус останется.
	Status(svc Service) (ServiceState, error)
	Start(svc Service) (string, error)
	Stop(svc Service) (string, error)
	Restart(svc Service) (string, error)
}

// ServiceState — состояние юнита, не зависящее от платформы.
//
// Loaded на iOS означает «есть в launchd», на Android — «супервизор знает
// такой юнит»; State — человекочитаемое состояние (running/stopped/backoff/
// missing). Uptime уже отформатирован: на iOS это etime из ps, на Android —
// время с последнего старта ребёнка.
type ServiceState struct {
	Loaded   bool
	State    string
	PID      int
	LastExit int
	Uptime   string
	Err      string
}

// formatUptime превращает секунды в компактную строку вида 1h02m03s.
func formatUptime(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	d = d.Round(time.Second)
	if d < time.Minute {
		return d.String()
	}
	h := d / time.Hour
	m := (d % time.Hour) / time.Minute
	s := (d % time.Minute) / time.Second
	out := ""
	if h > 0 {
		out += itoa(int(h)) + "h"
	}
	out += pad2(int(m)) + "m"
	if s > 0 {
		out += pad2(int(s)) + "s"
	}
	return out
}

func pad2(n int) string {
	if n < 10 {
		return "0" + itoa(n)
	}
	return itoa(n)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
