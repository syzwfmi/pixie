package vault

import (
	"strings"
	"testing"
)

// style_test.go — темы задаются атрибутом html[data-theme], а не системной
// схемой: дефолт (deepseek) не должен переворачиваться в светлый на машине,
// где включена светлая тема ОС. Поэтому prefers-color-scheme из CSS убран, а
// color-scheme у html ровно один на тему.
func TestThemesDeclared(t *testing.T) {
	for _, want := range []string{
		"--bg:#0f1115", // deepseek в :root
		`html[data-theme="amoled"]{`,
		`html[data-theme="light"]{`,
		"color-scheme:dark",
		"color-scheme:light",
	} {
		if !strings.Contains(vaultCSS, want) {
			t.Errorf("в CSS нет %q", want)
		}
	}
	if strings.Contains(vaultCSS, "@media (prefers-color-scheme") {
		t.Error("prefers-color-scheme вернулся: он перебивает явный выбор темы")
	}
	if n := strings.Count(vaultCSS, "color-scheme:dark"); n != 1 {
		t.Fatalf("color-scheme:dark встречается %d раз, ожидался 1", n)
	}
	if n := strings.Count(vaultCSS, "color-scheme:light"); n != 1 {
		t.Fatalf("color-scheme:light встречается %d раз, ожидался 1", n)
	}
	// .btn{display:inline-flex} перебивает браузерное [hidden]{display:none},
	// поэтому «исходник» без этого правила виден в режиме чтения.
	if !strings.Contains(vaultCSS, "[hidden]{display:none") {
		t.Error("нет правила [hidden]{display:none} — hidden не скроет .btn")
	}
	// Дефолтные переменные deepseek объявлены до переопределений тем.
	if rootIdx, amoledIdx := strings.Index(vaultCSS, "--bg:#0f1115"), strings.Index(vaultCSS, `html[data-theme="amoled"]`); rootIdx < 0 || rootIdx > amoledIdx {
		t.Fatal("переменные deepseek должны идти до html[data-theme=amoled]")
	}
	// Каждая тема из themeDefs обязана иметь и CSS-блок, и цвет строки
	// статуса: иначе она молча откатится в deepseek или покрасит адресную
	// строку чужим фоном.
	for _, d := range themeDefs {
		if d.ID != themeDefault && !strings.Contains(vaultCSS, `html[data-theme="`+d.ID+`"]{`) {
			t.Errorf("тема %s: нет блока html[data-theme=%q]", d.ID, d.ID)
		}
		if len(d.Color) != 7 || d.Color[0] != '#' {
			t.Errorf("тема %s: цвет %q не #rrggbb", d.ID, d.Color)
		}
		if strings.TrimSpace(d.Label) == "" {
			t.Errorf("тема %s: пустая подпись", d.ID)
		}
		if got := themeColor(d.ID); got != d.Color {
			t.Errorf("themeColor(%s) = %q, ждали %q", d.ID, got, d.Color)
		}
	}
	if !validTheme(themeDefault) {
		t.Fatal("дефолтная тема не проходит validTheme")
	}
	if validTheme("evil") {
		t.Fatal("validTheme принимает неизвестную тему")
	}
}
