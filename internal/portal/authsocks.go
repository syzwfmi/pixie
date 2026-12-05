package portal

// authsocks.go — локальный SOCKS5 с обязательной авторизацией.
//
// Портал публикует наружу не сам открытый выход (1081/1082), а этот листенер:
// он слушает только петлю и пускает клиента лишь после user/pass. Так
// SSHTUN остаётся без учётки для локальных потребителей (бот, tgwsproxy), а
// внешний адрес pinggy — с паролем, который можно менять в панели.
//
// Поддерживается только CONNECT (RFC 1928): UDP ASSOCIATE не нужен, а
// BIND давно никем не используется.

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"time"
)

const (
	socksVersion = 0x05

	socksCmdConnect = 0x01

	socksAuthUserPass = 0x02
	socksAuthNone     = 0x00
	socksAuthNoAccept = 0xFF

	// коды ответов SOCKS5
	socksRepSuccess       = 0x00
	socksRepGeneralFail   = 0x01
	socksRepHostUnreach   = 0x04
	socksRepCmdNotSupport = 0x07
)

// serveAuthSocks поднимает SOCKS5 на cfg.AuthListen и проксирует CONNECT
// через выход из cfg (warp/sshtun/direct). Листенер закрывается вместе с ctx.
func (r *Runner) serveAuthSocks(ctx context.Context, cfg Config) (net.Listener, error) {
	ln, err := net.Listen("tcp", cfg.AuthListen)
	if err != nil {
		return nil, fmt.Errorf("portal: socks5 %s: %w", cfg.AuthListen, err)
	}
	r.logf("portal: SOCKS5 с авторизацией слушает %s", ln.Addr())
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go r.serveAuthConn(ctx, cfg, c)
		}
	}()
	return ln, nil
}

// serveAuthConn — один клиент: рукопожатие с паролем, CONNECT, проброс байтов.
func (r *Runner) serveAuthConn(ctx context.Context, cfg Config, c net.Conn) {
	defer c.Close()
	// Дедлайн нужен только на рукопожатие: клиент может молчать, а медленный
	// выход (WARP до Telegram DC — до 20 с) иначе обрывал бы соединение ровно
	// в момент ответа на CONNECT. После запроса дедлайн снимаем.
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))

	if err := socksServerHandshake(c, cfg.AuthUser, cfg.AuthPass); err != nil {
		return
	}
	target, cmd, err := socksReadRequest(c)
	if err != nil {
		_ = socksReply(c, socksRepGeneralFail)
		return
	}
	if cmd != socksCmdConnect {
		_ = socksReply(c, socksRepCmdNotSupport)
		return
	}
	_ = c.SetDeadline(time.Time{})
	up, err := dialTarget(ctx, cfg, target)
	if err != nil {
		r.logf("portal: socks5 %s -> %s: %v", c.RemoteAddr(), target, err)
		_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_ = socksReply(c, socksRepHostUnreach)
		return
	}
	defer up.Close()
	_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if err := socksReply(c, socksRepSuccess); err != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})

	// Как и в forward(): закрываем апстрим после клиента, чтобы вторая копия
	// разблокировалась; лишний Close безвреден.
	go func() {
		_, _ = io.Copy(up, c)
		_ = up.Close()
	}()
	_, _ = io.Copy(c, up)
}

// socksServerHandshake — приветствие и RFC 1929. Клиент, не предложивший
// user/pass, получает 0xFF и соединение закрывается: анонимного входа нет.
func socksServerHandshake(c net.Conn, user, pass string) error {
	head := make([]byte, 2)
	if _, err := io.ReadFull(c, head); err != nil {
		return err
	}
	if head[0] != socksVersion {
		return fmt.Errorf("socks5: версия %d", head[0])
	}
	methods := make([]byte, int(head[1]))
	if _, err := io.ReadFull(c, methods); err != nil {
		return err
	}
	offered := false
	for _, m := range methods {
		if m == socksAuthUserPass {
			offered = true
		}
	}
	if !offered {
		_, _ = c.Write([]byte{socksVersion, socksAuthNoAccept})
		return fmt.Errorf("socks5: клиент не предложил user/pass")
	}
	if _, err := c.Write([]byte{socksVersion, socksAuthUserPass}); err != nil {
		return err
	}

	// RFC 1929: ver=1, ulen, uname, plen, passwd.
	ver := make([]byte, 2)
	if _, err := io.ReadFull(c, ver); err != nil {
		return err
	}
	if ver[0] != 0x01 {
		return fmt.Errorf("socks5: версия авторизации %d", ver[0])
	}
	u := make([]byte, int(ver[1]))
	if _, err := io.ReadFull(c, u); err != nil {
		return err
	}
	pl := make([]byte, 1)
	if _, err := io.ReadFull(c, pl); err != nil {
		return err
	}
	p := make([]byte, int(pl[0]))
	if _, err := io.ReadFull(c, p); err != nil {
		return err
	}
	// Сравниваем обе половины всегда, без раннего выхода: длина ответа не
	// должна выдавать, что именно не совпало.
	okUser := subtle.ConstantTimeCompare(u, []byte(user)) == 1
	okPass := subtle.ConstantTimeCompare(p, []byte(pass)) == 1
	if !okUser || !okPass {
		_, _ = c.Write([]byte{0x01, 0x01})
		return fmt.Errorf("socks5: неверные user/pass")
	}
	_, err := c.Write([]byte{0x01, 0x00})
	return err
}

// socksReadRequest разбирает запрос CONNECT и возвращает host:port цели.
func socksReadRequest(c net.Conn) (target string, cmd byte, err error) {
	h := make([]byte, 4)
	if _, err = io.ReadFull(c, h); err != nil {
		return "", 0, err
	}
	if h[0] != socksVersion {
		return "", 0, fmt.Errorf("socks5: версия запроса %d", h[0])
	}
	cmd = h[1]

	var host string
	switch h[3] {
	case 0x01: // IPv4
		b := make([]byte, 4)
		if _, err = io.ReadFull(c, b); err != nil {
			return "", cmd, err
		}
		host = net.IP(b).String()
	case 0x03: // домен
		l := make([]byte, 1)
		if _, err = io.ReadFull(c, l); err != nil {
			return "", cmd, err
		}
		b := make([]byte, int(l[0]))
		if _, err = io.ReadFull(c, b); err != nil {
			return "", cmd, err
		}
		host = string(b)
	case 0x04: // IPv6
		b := make([]byte, 16)
		if _, err = io.ReadFull(c, b); err != nil {
			return "", cmd, err
		}
		host = net.IP(b).String()
	default:
		return "", cmd, fmt.Errorf("socks5: неизвестный тип адреса %d", h[3])
	}

	p := make([]byte, 2)
	if _, err = io.ReadFull(c, p); err != nil {
		return "", cmd, err
	}
	return net.JoinHostPort(host, fmt.Sprint(binary.BigEndian.Uint16(p))), cmd, nil
}

// socksReply отправляет ответ сервера (BND.ADDR = 0.0.0.0:0).
func socksReply(c net.Conn, code byte) error {
	_, err := c.Write([]byte{socksVersion, code, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
	return err
}
