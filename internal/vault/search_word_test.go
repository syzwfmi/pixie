package vault

import (
	"testing"
)

// TestSearchWordMode — «слово:» ищет целые слова по тексту заметок: границы
// слов по юникоду (кириллица), несколько слов = И, регистр не важен.
func TestSearchWordMode(t *testing.T) {
	dir := t.TempDir()
	v, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "Точная форма.md", "Басовый ключ тут чужой.\nА вот бас стоит отдельно.\nБАС ещё раз, заглавными.\n")
	writeFile(t, dir, "Только часть слова.md", "басня и басовитый — не те слова\n")
	writeFile(t, dir, "Два слова.md", "бас и барабан вместе\n")

	// Целое слово: строки с «бас» из обеих заметок, не «басовый»/«басня».
	hits, err := v.Search("слово:бас", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 3 {
		t.Fatalf("ожидали 3 хита, получили %d: %+v", len(hits), hits)
	}
	// Строки в оригинальном регистре.
	var inForm []Hit
	for _, h := range hits {
		if h.Title == "Точная форма" {
			inForm = append(inForm, h)
		}
	}
	if len(inForm) != 2 || inForm[0].Line != 2 || inForm[0].Text != "А вот бас стоит отдельно." ||
		inForm[1].Line != 3 || inForm[1].Text != "БАС ещё раз, заглавными." {
		t.Fatalf("хиты по «Точная форма» не те: %+v", inForm)
	}

	// Слово, встречающееся только как часть других слов, — пусто.
	hits, err = v.Search("слово:басовитый", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("«басовитый» должен найтись как целое слово: %+v", hits)
	}
	hits, _ = v.Search("слово:басн", 50)
	if len(hits) != 0 {
		t.Fatalf("«басн» — не целое слово, не должно находиться: %+v", hits)
	}

	// Несколько слов — И: заметка с обоими словами находится, с одним — нет.
	hits, _ = v.Search("слово:бас барабан", 50)
	if len(hits) != 1 || hits[0].Title != "Два слова" {
		t.Fatalf("И-режим: %+v", hits)
	}

	// Пунктуация по краям — не буква, совпадение засчитывается.
	writeFile(t, dir, "Пунктуация.md", "«бас», бас-гитара, (бас)\n")
	hits, _ = v.Search("слово:бас", 50)
	if len(hits) != 4 { // 3 прежних + строка «бас-гитара…» из новой заметки
		t.Fatalf("пунктуация по краям должна считаться границей: %+v", hits)
	}
}
