package panel

// Защита от дурака для встроенного терминала: перед записью строки в pty
// панель смотрит на неё и на самые катастрофичные шаблоны просит одноразовый
// код из Google Authenticator (тот же, что на SSH).
//
// Это НЕ граница безопасности. Кто уже умеет слать запросы в /panel/api/shell,
// тот может собрать команду по частям, позвать base64, написать скрипт или
// просто воспользоваться ssh — и обойдёт проверку. Задача другая: не дать
// случайно набранной строке (`rm -rf /` с промахом по табу) сработать без
// второго подтверждения.
//
// Поэтому правил немного и только про «одной строкой и не отменить»:
// корень, разделы, диски, права на них, перезагрузка. Обычное `rm -rf ./build`
// или `rm -rf /var/mobile/pixie/logs` не трогаем.

import (
	"path"
	"regexp"
	"strings"
)

type guardRule struct {
	re     *regexp.Regexp
	reason string
}

var shellGuardRules = []guardRule{
	{
		regexp.MustCompile(`(?i)\bdd\b[^\n]*\bof\s*=\s*/dev/`),
		"запись образа прямо на устройство (dd of=/dev/…)",
	},
	{
		regexp.MustCompile(`(?i)(^|[;&|]\s*)(sudo\s+)?(mkfs(\.[a-z0-9]+)?|newfs(_[a-z0-9]+)?)\b`),
		"форматирование раздела (mkfs/newfs)",
	},
	{
		regexp.MustCompile(`(?i)\bdiskutil\s+(erase|partition|zero)`),
		"стирание диска (diskutil erase)",
	},
	{
		regexp.MustCompile(`(?i)\bfind\s+/(\s|$)[^\n]*(-delete|-exec\s+rm)\b`),
		"find по корню с -delete или -exec rm",
	},
	{
		regexp.MustCompile(`(?i)(^|[;&|]\s*)(sudo\s+)?(reboot|shutdown|halt)\b`),
		"перезагрузка или выключение устройства",
	},
	{
		regexp.MustCompile(`(?i)\blaunchctl\s+(reboot|halt)\b`),
		"перезагрузка через launchctl",
	},
}

// rootTargets — то, что сносится только вместе с телефоном. Список короткий
// намеренно: чем он длиннее, тем чаще OTP просят зря и тем быстрее его
// начинают вводить не глядя.
var rootTargets = map[string]bool{
	"/":             true,
	"/var":          true,
	"/var/jb":       true,
	"/var/mobile":   true,
	"/var/root":     true,
	"/var/db":       true,
	"/private":      true,
	"/System":       true,
	"/Library":      true,
	"/usr":          true,
	"/bin":          true,
	"/sbin":         true,
	"/etc":          true,
	"/dev":          true,
	"/tmp":          true,
	"/Applications": true,
	"/Users":        true,
	"/Volumes":      true,
}

// shellGuardReason возвращает причину, по которой строку надо подтвердить
// одноразовым кодом. Пустая строка — команда обычная.
func shellGuardReason(data string) string {
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == "" {
			continue
		}
		for _, seg := range splitCommandSegments(line) {
			if target, ok := rmOnRoot(seg); ok {
				return "rm -r по " + target
			}
			if cmd, target, ok := recursiveMetaOnRoot(seg); ok {
				return cmd + " -R по " + target
			}
			if target, ok := mvOnRoot(seg); ok {
				return "mv раздела " + target
			}
		}
		for _, rule := range shellGuardRules {
			if rule.re.MatchString(line) {
				return rule.reason
			}
		}
	}
	return ""
}

// splitCommandSegments режет строку по разделителям команд. Кавычки и
// подстановки не разбираем: для «не дать промахнуться» этого достаточно.
func splitCommandSegments(line string) []string {
	seg := strings.FieldsFunc(line, func(r rune) bool {
		return r == ';' || r == '&' || r == '|'
	})
	out := make([]string, 0, len(seg))
	for _, s := range seg {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// rmOnRoot ловит `rm` с рекурсией по корню: `rm -rf /`, `rm -r --no-preserve-root /var`,
// `rm -rf ~/*`. Возвращает цель из строки, чтобы человек увидел, что именно
// панель посчитала опасным.
func rmOnRoot(seg string) (string, bool) {
	f := strings.Fields(seg)
	for len(f) > 0 {
		switch f[0] {
		case "sudo", "command", "builtin", "nohup":
			f = f[1:]
			continue
		}
		break
	}
	if len(f) == 0 || path.Base(f[0]) != "rm" {
		return "", false
	}

	recursive := false
	var targets []string
	for _, a := range f[1:] {
		if strings.HasPrefix(a, "-") && a != "-" {
			if strings.HasPrefix(a, "--") {
				switch strings.TrimPrefix(a, "--") {
				case "recursive", "recursive=true":
					recursive = true
				case "dir":
					recursive = true
				}
				continue
			}
			if strings.ContainsAny(strings.TrimPrefix(a, "-"), "rR") {
				recursive = true
			}
			continue
		}
		targets = append(targets, strings.Trim(a, `"'`))
	}
	if !recursive {
		return "", false
	}
	for _, t := range targets {
		if dangerousTarget(t) {
			return t, true
		}
	}
	return "", false
}

func dangerousTarget(t string) bool {
	if t == "" {
		return false
	}
	switch t {
	case ".", "..", "*", "/*", "/.*",
		"~", "~/", "~/*",
		"$HOME", "$HOME/", "${HOME}", "${HOME}/", "$HOME/*":
		return true
	}
	// /var/* — тот же корень, только с маской: сносит всё содержимое.
	if strings.HasSuffix(t, "/*") {
		t = strings.TrimSuffix(t, "/*")
	}
	if !strings.HasPrefix(t, "/") {
		return false
	}
	return rootTargets[path.Clean(t)]
}

// dangerousMetaTarget — цель для chmod/chown/mv. В отличие от rm, относительный
// `.` здесь обычная работа (`chmod -R u+w .` в своём каталоге), поэтому опасны
// только абсолютные корень/разделы и домашние маски.
func dangerousMetaTarget(t string) bool {
	if t == "" {
		return false
	}
	switch t {
	case "~", "~/", "~/*",
		"$HOME", "$HOME/", "${HOME}", "${HOME}/", "$HOME/*":
		return true
	}
	if strings.HasSuffix(t, "/*") {
		t = strings.TrimSuffix(t, "/*")
	}
	if !strings.HasPrefix(t, "/") {
		return false
	}
	return rootTargets[path.Clean(t)]
}

// unprefix убирает обёртки, за которыми всё равно та же команда.
func unprefix(f []string) []string {
	for len(f) > 0 {
		switch f[0] {
		case "sudo", "command", "builtin", "nohup":
			f = f[1:]
			continue
		}
		break
	}
	return f
}

// commandArgs отделяет опции от аргументов и сообщает, была ли рекурсия (-R
// или --recursive).
func commandArgs(in []string) (recursive bool, args []string) {
	for _, a := range in {
		if strings.HasPrefix(a, "-") && a != "-" {
			if strings.HasPrefix(a, "--") {
				if strings.TrimPrefix(a, "--") == "recursive" {
					recursive = true
				}
				continue
			}
			if strings.Contains(strings.TrimPrefix(a, "-"), "R") {
				recursive = true
			}
			continue
		}
		args = append(args, strings.Trim(a, `"'`))
	}
	return recursive, args
}

// recursiveMetaOnRoot ловит `chmod -R`/`chown -R`/`chgrp -R` по корню и
// разделам: одной строкой меняются права на всей системе.
func recursiveMetaOnRoot(seg string) (cmd, target string, ok bool) {
	f := unprefix(strings.Fields(seg))
	if len(f) < 2 {
		return "", "", false
	}
	name := path.Base(f[0])
	switch name {
	case "chmod", "chown", "chgrp":
	default:
		return "", "", false
	}
	recursive, args := commandArgs(f[1:])
	if !recursive || len(args) < 2 {
		return "", "", false
	}
	// Первый аргумент — режим (chmod) или владелец (chown/chgrp).
	for _, t := range args[1:] {
		if dangerousMetaTarget(t) {
			return name, t, true
		}
	}
	return "", "", false
}

// mvOnRoot ловит перенос корня/раздела: `mv /var /tmp/x` уносит систему целиком.
func mvOnRoot(seg string) (string, bool) {
	f := unprefix(strings.Fields(seg))
	if len(f) < 3 || path.Base(f[0]) != "mv" {
		return "", false
	}
	_, args := commandArgs(f[1:])
	if len(args) < 2 {
		return "", false
	}
	// Последний аргумент — цель переноса, её не проверяем: писать в /var — норма.
	for _, t := range args[:len(args)-1] {
		if dangerousMetaTarget(t) {
			return t, true
		}
	}
	return "", false
}
