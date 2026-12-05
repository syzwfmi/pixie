package panel

// Проверка одноразового кода Google Authenticator внутри панели.
//
// Секрет тот же, что у SSH-входа: pam_google_authenticator читает
// ~/.google_authenticator. Копию секрета не заводим — панель работает под
// root и читает файл пользователя mobile как есть. Поэтому код в приложении
// один и тот же для ssh и для подтверждения команд в терминале.
//
// Проверка идёт по RFC 6238 (TOTP, SHA-1, 6 цифр, шаг 30 с) с окном ±30 с:
// часы телефона и приложения — одни и те же, но окно спасает от округления
// на границе шага.

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// otpSecretPaths — где искать секрет. Сначала mobile: sshd пускает по OTP
// именно под ним, а root-копию мог никто и не создавать.
var otpSecretPaths = []string{
	"/var/mobile/.google_authenticator",
	"/var/root/.google_authenticator",
}

const (
	otpDigits    = 6
	otpStep      = 30 * time.Second
	otpFailLimit = 8                // неудачных попыток
	otpFailSpan  = 10 * time.Minute // в этом окне
)

var otpState struct {
	sync.Mutex
	lastCounter uint64
	used        bool
	fails       []time.Time
}

// decodeOTPSecret разбирает первую строку файла google-authenticator:
// base32-секрет, дальше опции через пробел (" RATE_LIMIT 3 30").
func decodeOTPSecret(line string) ([]byte, error) {
	line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
	if i := strings.IndexAny(line, " \t#"); i >= 0 {
		line = line[:i]
	}
	line = strings.ToUpper(strings.ReplaceAll(line, " ", ""))
	if line == "" {
		return nil, errors.New("пустой секрет")
	}
	// Google Authenticator пишет секрет без padding.
	enc := base32.StdEncoding.WithPadding(base32.NoPadding)
	secret, err := enc.DecodeString(line)
	if err != nil {
		return nil, err
	}
	return secret, nil
}

func loadOTPSecret() ([]byte, error) {
	for _, p := range otpSecretPaths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		line := string(b)
		if i := strings.IndexByte(line, '\n'); i >= 0 {
			line = line[:i]
		}
		secret, err := decodeOTPSecret(line)
		if err == nil && len(secret) > 0 {
			return secret, nil
		}
	}
	return nil, errors.New("секрет OTP не найден на устройстве")
}

// totpCode считает код для конкретного шага (номер 30-секундного окна).
func totpCode(secret []byte, counter uint64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%0*d", otpDigits, bin%1_000_000)
}

// verifyOTP проверяет код и не даёт использовать один и тот же дважды:
// в отличие от pam_google_authenticator, здесь нет DISALLOW_REUSE, а
// повторять код из приложения в одном окне — обычная ошибка.
func verifyOTP(code string, now time.Time) error {
	code = strings.TrimSpace(code)
	if len(code) != otpDigits {
		return errors.New("код — 6 цифр")
	}
	if _, err := strconv.Atoi(code); err != nil {
		return errors.New("код — 6 цифр")
	}

	otpState.Lock()
	if n := countRecentFails(now); n >= otpFailLimit {
		otpState.Unlock()
		return errors.New("слишком много неверных кодов — подожди пару минут")
	}
	otpState.Unlock()

	secret, err := loadOTPSecret()
	if err != nil {
		return err
	}
	counter := uint64(now.Unix() / int64(otpStep/time.Second))
	for _, delta := range []int64{0, -1, 1} {
		c := uint64(int64(counter) + delta)
		if totpCode(secret, c) != code {
			continue
		}
		otpState.Lock()
		defer otpState.Unlock()
		if otpState.used && c <= otpState.lastCounter {
			return errors.New("этот код уже использован — дождись следующего")
		}
		otpState.used, otpState.lastCounter = true, c
		otpState.fails = nil
		return nil
	}

	otpState.Lock()
	otpState.fails = append(otpState.fails, now)
	countRecentFails(now) // подрезаем хвост
	otpState.Unlock()
	return errors.New("неверный код")
}

// countRecentFails оставляет в истории только попытки за последние otpFailSpan.
// Вызывается под otpState.
func countRecentFails(now time.Time) int {
	keep := otpState.fails[:0]
	for _, t := range otpState.fails {
		if now.Sub(t) < otpFailSpan {
			keep = append(keep, t)
		}
	}
	otpState.fails = keep
	return len(keep)
}
