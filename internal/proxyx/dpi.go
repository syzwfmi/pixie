package proxyx

// dpi.go — обход DPI в духе zapret: клиентский ClientHello режется на несколько
// TCP-сегментов так, чтобы имя в SNI не попало в один пакет целиком.
//
// Зачем: часть провайдеров не блокирует адрес, а разбирает первый пакет
// TLS-сессии и рвёт соединение по имени из SNI. Когда имя разорвано между
// сегментами, парсер на пути видит обрывок и пропускает поток. Это ровно то,
// что делает zapret флагом --dpi-desync=split2, только у нас разрез ставится
// по границам расширения server_name, а не по фиксированному смещению.
//
// Ограничения, проверенные на живом канале: если провайдер режет сам IP
// (как 162.159.198.2 у МТС), дробление не спасает — пакеты не доходят ни в
// каком виде. Поэтому режим включается либо явно в конфиге, либо автоматически
// по результату probe.go: там видно, что без дробления не проходит ни один
// эндпоинт, а с ним — проходит.

import (
	"net"
	"sort"
	"time"
)

// dpiConfig — настройки обхода. Нулевое значение означает «выключено».
type dpiConfig struct {
	// Mode: "" или "off" — не трогать поток; "split" — резать ClientHello.
	Mode string `json:"mode,omitempty"`
	// Pieces — на сколько сегментов резать (2 по умолчанию).
	Pieces int `json:"pieces,omitempty"`
	// DelayMS — пауза между сегментами. Ноль — отправлять подряд: ядро всё
	// равно отдаёт их отдельными пакетами, потому что TCP_NODELAY включён.
	DelayMS int `json:"delay_ms,omitempty"`
	// At: "sni" (по умолчанию) — разрез по границам имени в SNI;
	// "fixed" — по смещению Offset от начала записи.
	At     string `json:"at,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

// enabled сообщает, нужно ли вообще вмешиваться в поток.
func (d dpiConfig) enabled() bool {
	return d.Mode == "split"
}

// normalize приводит настройки к рабочему виду.
func (d dpiConfig) normalize() dpiConfig {
	if d.Mode == "" || d.Mode == "off" {
		return dpiConfig{}
	}
	if d.Pieces < 2 {
		d.Pieces = 2
	}
	if d.At != "fixed" {
		d.At = "sni"
	}
	if d.DelayMS < 0 {
		d.DelayMS = 0
	}
	return d
}

// fragConn режет первый Write (это и есть ClientHello) на сегменты.
//
// Дальше соединение работает как обычное: TLS уже установлен, и дробить
// прикладной поток нельзя — это только добавит накладных расходов.
type fragConn struct {
	net.Conn
	dpi   dpiConfig
	delay time.Duration
	done  bool
}

func (c *fragConn) Write(b []byte) (int, error) {
	if c.done {
		return c.Conn.Write(b)
	}
	c.done = true
	cuts := clientHelloCuts(b, c.dpi)
	if len(cuts) == 0 {
		return c.Conn.Write(b)
	}

	prev := 0
	written := 0
	for _, cut := range cuts {
		if cut <= prev || cut >= len(b) {
			continue
		}
		n, err := c.Conn.Write(b[prev:cut])
		written += n
		if err != nil {
			return written, err
		}
		prev = cut
		if c.delay > 0 {
			time.Sleep(c.delay)
		}
	}
	n, err := c.Conn.Write(b[prev:])
	written += n
	return written, err
}

// clientHelloCuts вычисляет точки разреза ClientHello.
//
// Для режима "sni" это начало и конец имени в расширении server_name: так
// DPI видит два сегмента, ни в одном из которых нет полного имени. Для
// "fixed" — одно смещение Offset (или несколько равных частей до него).
func clientHelloCuts(b []byte, d dpiConfig) []int {
	if !d.enabled() {
		return nil
	}
	if d.At == "fixed" {
		if d.Offset <= 0 || d.Offset >= len(b) {
			return nil
		}
		if d.Pieces <= 2 {
			return []int{d.Offset}
		}
		step := d.Offset / d.Pieces
		if step <= 0 {
			return []int{d.Offset}
		}
		var cuts []int
		for i := 1; i < d.Pieces; i++ {
			cuts = append(cuts, i*step)
		}
		return cuts
	}

	start, end, ok := clientHelloSNI(b)
	if !ok {
		return nil
	}
	// Режем так, чтобы ни в одном сегменте не было полного имени: граница —
	// начало расширения server_name и доли длины самого имени. Сегмент
	// «имя целиком», отделённый от записи, тоже соблазнителен для DPI.
	cuts := []int{start}
	step := (end - start) / d.Pieces
	if step <= 0 {
		cuts = append(cuts, end)
	} else {
		for i := 1; i < d.Pieces; i++ {
			cuts = append(cuts, start+i*step)
		}
	}
	sort.Ints(cuts)
	var out []int
	for _, c := range cuts {
		if c <= 0 || c >= len(b) {
			continue
		}
		if len(out) > 0 && out[len(out)-1] == c {
			continue
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// clientHelloSNI находит границы имени в расширении server_name.
// Возвращает смещения в исходном срезе: b[start:end] — само имя.
func clientHelloSNI(b []byte) (int, int, bool) {
	errBad := func() (int, int, bool) { return 0, 0, false }
	if len(b) < 6 || b[0] != 0x16 {
		return errBad() // не TLS handshake record
	}
	recLen := int(b[3])<<8 | int(b[4])
	if 5+recLen > len(b) {
		recLen = len(b) - 5
	}
	p := 5
	if p+4 > len(b) || b[p] != 0x01 {
		return errBad() // не ClientHello
	}
	hsLen := int(b[p+1])<<16 | int(b[p+2])<<8 | int(b[p+3])
	p += 4
	if p+hsLen > 5+recLen {
		hsLen = 5 + recLen - p
	}
	end := p + hsLen
	// legacy_version(2) + random(32)
	if p+34 > end {
		return errBad()
	}
	p += 34
	// session_id
	if p+1 > end {
		return errBad()
	}
	p += 1 + int(b[p])
	// cipher_suites
	if p+2 > end {
		return errBad()
	}
	p += 2 + int(b[p])<<8 + int(b[p+1])
	// compression_methods
	if p+1 > end {
		return errBad()
	}
	p += 1 + int(b[p])
	// extensions
	if p+2 > end {
		return errBad()
	}
	extLen := int(b[p])<<8 | int(b[p+1])
	p += 2
	extEnd := p + extLen
	if extEnd > end {
		extEnd = end
	}
	for p+4 <= extEnd {
		typ := int(b[p])<<8 | int(b[p+1])
		ln := int(b[p+2])<<8 | int(b[p+3])
		p += 4
		if p+ln > extEnd {
			return errBad()
		}
		if typ == 0x0000 { // server_name
			q := p
			if q+2 > p+ln {
				return errBad()
			}
			listLen := int(b[q])<<8 | int(b[q+1])
			q += 2
			if q+listLen > p+ln {
				listLen = p + ln - q
			}
			listEnd := q + listLen
			for q+3 <= listEnd {
				nameType := b[q]
				nameLen := int(b[q+1])<<8 | int(b[q+2])
				q += 3
				if q+nameLen > listEnd {
					return errBad()
				}
				if nameType == 0 { // host_name
					return q, q + nameLen, true
				}
				q += nameLen
			}
			return errBad()
		}
		p += ln
	}
	return errBad()
}

// wrapDPI оборачивает соединение, если режим включён. Разрез считается по
// первому Write, то есть ровно по ClientHello.
func wrapDPI(c net.Conn, d dpiConfig) net.Conn {
	if !d.enabled() {
		return c
	}
	return &fragConn{Conn: c, dpi: d, delay: time.Duration(d.DelayMS) * time.Millisecond}
}
