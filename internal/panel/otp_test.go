package panel

import (
	"testing"
	"time"
)

// Векторы из RFC 6238 (SHA-1, secret "12345678901234567890"): берём последние
// 6 цифр из опубликованных 8-значных значений.
func TestTOTPCodeRFC6238(t *testing.T) {
	secret, err := decodeOTPSecret("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")
	if err != nil {
		t.Fatalf("секрет: %v", err)
	}
	cases := []struct {
		unix int64
		want string
	}{
		{59, "287082"},
		{1111111109, "081804"},
		{1111111111, "050471"},
		{1234567890, "005924"},
		{2000000000, "279037"},
		{20000000000, "353130"},
	}
	for _, c := range cases {
		got := totpCode(secret, uint64(c.unix/30))
		if got != c.want {
			t.Errorf("t=%d: got %s, want %s", c.unix, got, c.want)
		}
	}
}

func TestDecodeOTPSecretFile(t *testing.T) {
	// Строка как в ~/.google_authenticator: секрет, затем опции.
	// Значение — тестовая заглушка, не боевой секрет.
	secret, err := decodeOTPSecret("JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP\r")
	if err != nil {
		t.Fatalf("секрет: %v", err)
	}
	if len(secret) == 0 {
		t.Fatal("пустой секрет")
	}
	// Тот же секрет с опциями и мусором после пробела.
	secret2, err := decodeOTPSecret("jbswy3dpehpk3pxpjbswy3dpehpk3pxp RATE_LIMIT 3 30")
	if err != nil {
		t.Fatalf("секрет с опциями: %v", err)
	}
	if len(secret2) != len(secret) {
		t.Fatalf("длина: %d != %d", len(secret2), len(secret))
	}
}

func TestVerifyOTPRejectsBadFormat(t *testing.T) {
	now := time.Unix(1700000000, 0)
	for _, code := range []string{"", "12345", "1234567", "abcdef", "12 34 56"} {
		if err := verifyOTP(code, now); err == nil {
			t.Errorf("%q: приняли некорректный код", code)
		}
	}
}
