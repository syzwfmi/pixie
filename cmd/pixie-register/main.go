// pixie-register — регистрация нового WARP-аккаунта для MASQUE.
//
// Нужен потому, что api.cloudflareclient.com с iPhone не открывается (TSPU),
// а с компьютера — открывается. Печатает JSON аккаунта в формате поля
// warp.warp.masque.account, его достаточно вставить в etc/warp.json.
//
//	pixie-register -name pixie2 -out account.json
//
// С телефона прямой путь до API не работает (провайдер режет), поэтому там
// регистрируют через свой же SSH-туннель:
//
//	pixie-register -name pixie2 -socks 127.0.0.1:1081
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"pixie/internal/proxyx"
)

func main() {
	name := flag.String("name", "pixie", "имя устройства в панели Cloudflare")
	out := flag.String("out", "", "файл для JSON аккаунта (по умолчанию stdout)")
	socks := flag.String("socks", "", "SOCKS5, через который ходить (обычно 127.0.0.1:1081)")
	flag.Parse()

	var (
		acc *proxyx.MasqueAccount
		err error
	)
	if *socks != "" {
		acc, err = proxyx.RegisterMasqueAccountVia(*name, *socks, "", "")
	} else {
		acc, err = proxyx.RegisterMasqueAccount(*name)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ошибка:", err)
		os.Exit(1)
	}
	b, err := json.Marshal(acc)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ошибка:", err)
		os.Exit(1)
	}
	if *out == "" {
		fmt.Println(string(b))
		return
	}
	if err := os.WriteFile(*out, b, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "ошибка:", err)
		os.Exit(1)
	}
	// В консоль — только то, что не секрет.
	fmt.Printf("endpoint_v4=%s endpoint_v6=%s h2v4=%s ipv4=%s ipv6=%s\n",
		acc.EndpointV4, acc.EndpointV6, acc.EndpointH2V4, acc.IPv4, acc.IPv6)
}
