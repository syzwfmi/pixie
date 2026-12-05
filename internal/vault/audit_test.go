package vault

// audit_test.go — временный зонд: что из «обсидиановского» синтаксиса реально
// превращается в HTML, а что проходит как текст. Удаляется после проверки.

import (
	"fmt"
	"testing"
)

func TestAudit(t *testing.T) {
	v, _ := newTestVault(t)
	r := NewRenderer(v, "")
	src := "# Заголовок\n\n" +
		"Обычный **жирный**, *курсив*, ~~зачёркнутый~~, ==подсветка==, `код`.\n\n" +
		"Инлайн-формула $I = mc^2$ и ещё $\\frac{a}{b}$.\n\n" +
		"$$\nI = \\frac{p^2}{\\rho c}\n$$\n\n" +
		"> [!warning] Осторожно\n> Это тело callout.\n\n" +
		"- [x] задача\n- [ ] вторая\n\n" +
		"| a | b |\n| - | - |\n| 1 | 2 |\n\n" +
		"Сноска[^1].\n\n[^1]: текст сноски\n\n" +
		"```chart\ntype: line\nlabels: [1, 2]\nseries:\n  - title: A\n    data: [3, 4]\n```\n\n" +
		"```mermaid\ngraph TD; A-->B;\n```\n\n" +
		"%% комментарий %%\n\n" +
		"#тег и #вложенный/тег\n\n" +
		"---\ntags: [музыка]\n---\n"
	out, err := r.Markdown(src, "Проба.md")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("===== HTML =====")
	fmt.Println(out)
}
