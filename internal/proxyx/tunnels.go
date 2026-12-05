package proxyx

// tunnels.go — два независимых конфига двух независимых процессов.
//
// Раньше один файл (etc/proxy.json) описывал оба выхода, причём секция ssh
// содержала блок warp, а секция warp — блок ssh. Процессы делили одну схему, а
// панель раздавала её через SaveSplit/ReadSplit: правка WARP шла через файл
// SSH, и наоборот.
//
// Теперь у каждого процесса свой файл и своя секция:
//
//	etc/sshtun.json  — только SSH-выход;   читает pixie-sshtun
//	etc/warpp.json   — только WARP-выход;  читает pixie-warpp
//
// Общего файла нет: правка WARP не касается SSH и наоборот. Старый
// комбинированный формат (Android, где один процесс обслуживает оба выхода)
// по-прежнему читается через ReadConfig — ReadSection понимает оба вида.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// SectionSSH и SectionWARP — имена выходов в конфиге и снимках состояния.
const (
	SectionSSH  = "ssh"
	SectionWARP = "warp"
)

// DefaultSection — дефолт одного выхода (тот же, что в DefaultConfig).
func DefaultSection(section string) EgressConfig {
	cfg := DefaultConfig()
	if section == SectionWARP {
		return cfg.WARP
	}
	return cfg.SSH
}

// sectionFile — то, что реально лежит в etc/sshtun.json или etc/warpp.json.
// Внутри только своя секция: в файле SSH нет ключа warp, в файле WARP — ssh.
type sectionFile struct {
	Enabled  bool        `json:"enabled"`
	Listen   string      `json:"listen"`
	Allow    []string    `json:"allow,omitempty"`
	User     string      `json:"user,omitempty"`
	Password string      `json:"password,omitempty"`
	HTTP     httpConfig  `json:"http"`
	SSH      *sshConfig  `json:"ssh,omitempty"`
	WARP     *warpConfig `json:"warp,omitempty"`
}

// ReadSection читает файл одного выхода. Понимает и новый формат (секция
// целиком), и старый комбинированный ({"ssh": {...}, "warp": {...}}), чтобы
// первый запуск после обновления подхватил прежние настройки.
func ReadSection(path, section string) (EgressConfig, error) {
	def := DefaultSection(section)
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return def, nil
		}
		return def, err
	}

	var probe map[string]json.RawMessage
	if err := json.Unmarshal(b, &probe); err != nil {
		return def, fmt.Errorf("%s: %w", path, err)
	}

	// Новый формат: у секции есть собственный enabled на верхнем уровне.
	if _, ok := probe["enabled"]; ok {
		var e EgressConfig
		if err := json.Unmarshal(b, &e); err != nil {
			return def, fmt.Errorf("%s: %w", path, err)
		}
		return e, nil
	}

	// Старый комбинированный файл: {"ssh": {...}, "warp": {...}}.
	raw := probe[section]
	if len(raw) == 0 {
		return def, nil
	}
	var e EgressConfig
	if err := json.Unmarshal(raw, &e); err != nil {
		return def, fmt.Errorf("%s: %s: %w", path, section, err)
	}
	return e, nil
}

// WriteSection пишет файл одного выхода: 0600 (там лежат пароли), атомарно.
func WriteSection(path, section string, e EgressConfig) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f := sectionFile{
		Enabled:  e.Enabled,
		Listen:   e.Listen,
		Allow:    e.Allow,
		User:     e.User,
		Password: e.Password,
		HTTP:     e.HTTP,
	}
	if section == SectionWARP {
		w := e.WARP
		f.WARP = &w
	} else {
		s := e.SSH
		f.SSH = &s
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadTunnels собирает общую форму (её ждёт панель) из двух файлов.
// Пустой warpPath — Android: один процесс и один комбинированный файл.
func ReadTunnels(sshPath, warpPath string) Config {
	if warpPath == "" {
		cfg, _ := ReadConfig(sshPath)
		return cfg
	}
	cfg := DefaultConfig()
	if e, err := ReadSection(sshPath, SectionSSH); err == nil {
		cfg.SSH = e
	}
	if e, err := ReadSection(warpPath, SectionWARP); err == nil {
		cfg.WARP = e
	}
	return cfg
}

// SaveTunnels пишет каждый выход в свой файл. Секреты берутся из текущих
// файлов на диске: панель видела только маску.
func SaveTunnels(sshPath, warpPath string, next Config) error {
	if warpPath == "" {
		return SaveConfig(sshPath, next)
	}
	old := ReadTunnels(sshPath, warpPath)
	next = mergeSecrets(old, next)
	if err := validateConfig(next); err != nil {
		return err
	}
	if err := WriteSection(sshPath, SectionSSH, next.SSH); err != nil {
		return err
	}
	return WriteSection(warpPath, SectionWARP, next.WARP)
}
