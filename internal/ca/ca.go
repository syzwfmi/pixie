// Package ca — корневые сертификаты там, где Go их не находит.
//
// crypto/x509 ищет системный бандл по фиксированному списку путей
// (/etc/ssl/certs/ca-certificates.crt, /etc/pki/tls/certs/ca-bundle.crt и т.п.).
// На Android ничего из этого нет: корни лежат отдельными файлами
// /system/etc/security/cacerts/<hash>.0, а с Android 14 — ещё и в
// /apex/com.android.conscrypt/cacerts. Приложения их видят (Bionic знает про
// эти каталоги), а статический Go-бинарь — нет, и любой HTTPS заканчивался
// «x509: certificate signed by unknown authority» при полностью живом TLS.
//
// Поэтому: если системного бандла не нашлось, собираем пул из каталогов
// Android. Если и там пусто — отдаём то, что даёт x509.SystemCertPool (iOS,
// macOS, обычный Linux), то есть поведение не меняется.
package ca

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// androidDirs — где Android хранит корни: системный раздел, APEX conscrypt
// (Android 14+) и пользовательские сертификаты.
var androidDirs = []string{
	"/system/etc/security/cacerts",
	"/apex/com.android.conscrypt/cacerts",
	"/data/misc/keychain/cacerts-added",
}

var (
	once   sync.Once
	pool   *x509.CertPool
	loaded int
)

// Pool возвращает пул корней. nil означает «пусть Go решает сам» — так
// вызывающий код не меняет поведение на платформах, где всё и так работает.
func Pool() *x509.CertPool {
	once.Do(func() {
		if p, n := fromDirs(androidDirs); n > 0 {
			pool, loaded = p, n
			return
		}
		if p, err := x509.SystemCertPool(); err == nil && p != nil {
			pool = p
		}
	})
	return pool
}

// Loaded — сколько сертификатов загружено из каталогов (0 — брали системный
// пул). Нужно для лога: по этой цифре видно, что пул не пустой.
func Loaded() int {
	Pool()
	return loaded
}

func fromDirs(dirs []string) (*x509.CertPool, int) {
	p := x509.NewCertPool()
	n := 0
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".0") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				continue
			}
			if p.AppendCertsFromPEM(b) {
				n++
			}
		}
	}
	return p, n
}
