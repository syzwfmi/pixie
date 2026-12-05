// pixie-pxe — процесс загрузки по сети. Один из четырёх компонентов pixie;
// панель и прокси живут отдельными юнитами и перезапускаются независимо.
//
//	proxyDHCP  UDP/67      bootfile offer for PXE ROMs
//	boot server UDP/4011   answer the PXE boot server discovery
//	TFTP       UDP/69      undionly.kpxe / ipxe.efi
//	HTTP       TCP/80      boot.ipxe, vmlinuz, initrd — статика для iPXE
//	NBD        TCP/10809-10811  read-only rootfs layers
//	NFSv3      TCP/2049    /persist export (mountd on the same port)
//
// Здесь нет ни SOCKS-туннелей, ни панели: панель читает состояние из
// run/pxe.json, который этот процесс обновляет раз в пару секунд. Поэтому
// правка прокси или логина в панели никогда не рвёт NBD-rootfs гостя.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"pixie/internal/host"
	"pixie/internal/pxe"
	"pixie/internal/web"
)

func main() {
	var (
		ip       = flag.String("ip", "192.168.1.73", "advertised IPv4 address (DHCP siaddr / option 66)")
		tftpRoot = flag.String("tftp-root", "/var/mobile/pixie/tftp", "TFTP root directory")
		httpRoot = flag.String("http-root", "/var/mobile/pixie/http", "HTTP root directory")
		nfsRoot  = flag.String("nfs-root", "/var/mobile/pixie/nfs/persist", "NFS export root")
		nfsPort  = flag.Int("nfs-port", 2049, "NFS + MOUNT port (TCP)")
		allow    = flag.String("allow", "192.168.1.0/24", "comma separated CIDRs allowed to mount NFS / NBD")
		nbdRoot  = flag.String("nbd-root", "/var/mobile/pixie/nbd/minimal.squashfs", "read-only rootfs image")
		nbdLive  = flag.String("nbd-live", "/var/mobile/pixie/nbd/minimal-live.squashfs", "read-only live image")
		nbdData  = flag.String("nbd-data", "/var/mobile/pixie/nbd/data.img", "legacy writable overlay image")
		nbdRootP = flag.Int("nbd-port-root", 10809, "NBD port for the root export")
		nbdLiveP = flag.Int("nbd-port-live", 10810, "NBD port for the live export")
		nbdDataP = flag.Int("nbd-port-data", 10811, "NBD port for the data export")
		logPath  = flag.String("log", "/var/mobile/pixie/logs/pixie-pxe.log", "log file")
		runDir   = flag.String("run-dir", "/var/mobile/pixie/run", "directory for the pxe.json snapshot")
		httpPort = flag.Int("http-port", 80, "HTTP port")
		tftpPort = flag.Int("tftp-port", 69, "TFTP port")
		dhcpPort = flag.Int("dhcp-port", 67, "proxyDHCP port")
		bootPort = flag.Int("boot-port", 4011, "PXE boot server port")
		ipxeURL  = flag.String("ipxe-url", "", "iPXE script URL (default http://<ip>/boot.ipxe)")
		bootBIOS = flag.String("boot-bios", "undionly.kpxe", "BIOS bootfile (relative to tftp-root)")
		bootEFI  = flag.String("boot-efi", "ipxe.efi", "EFI bootfile (relative to tftp-root)")
		only     = flag.String("only", "", "run only these services: nfs,nbd,dhcp,tftp,http")
		skip     = flag.String("skip", "", "skip these services")
		memLimit = flag.Int("memlimit", 384, "per-process jetsam memory limit in MB, 0 to leave it alone")

		dhcpPool  = flag.String("dhcp-pool", "", "выдавать адреса PXE-клиентам самим: 192.168.1.240-192.168.1.250 (пусто — чистый proxyDHCP)")
		dhcpMask  = flag.String("dhcp-mask", "", "маска для пула ('' = 255.255.255.0)")
		dhcpGW    = flag.String("dhcp-gw", "", "шлюз (option 3) для пула")
		dhcpDNS   = flag.String("dhcp-dns", "", "DNS (option 6) для пула ('' = шлюз)")
		dhcpLease = flag.Int("dhcp-lease", 3600, "lease для пула, секунды")
	)
	flag.Parse()

	h, err := host.Open(*logPath, *memLimit)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer h.Close()

	allowNets, err := parseAllow(*allow)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	enabled := map[string]bool{"nfs": true, "nbd": true, "dhcp": true, "boot": true, "tftp": true, "http": true}
	applyFilters(enabled, *only, *skip)

	if *ipxeURL == "" {
		*ipxeURL = fmt.Sprintf("http://%s/boot.ipxe", *ip)
	}

	poolStart, poolEnd, err := pxe.ParsePoolRange(*dhcpPool)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	sup := host.NewRunner(ctx, h.Logger)

	log.Printf("pixie-pxe starting: ip=%s nfs=%s:%d nbd=%s,%s",
		*ip, *nfsRoot, *nfsPort, *nbdRoot, *nbdLive)

	st := pxe.New(pxe.Config{
		IP:       *ip,
		TFTPRoot: *tftpRoot,
		NFSRoot:  *nfsRoot,
		NFSPort:  *nfsPort,
		DHCPPort: *dhcpPort,
		BootPort: *bootPort,
		TFTPPort: *tftpPort,
		IPXEURL:  *ipxeURL,
		BootBIOS: *bootBIOS,
		BootEFI:  *bootEFI,
		Allow:    allowNets,

		DHCPPoolStart: poolStart,
		DHCPPoolEnd:   poolEnd,
		DHCPMask:      *dhcpMask,
		DHCPGateway:   *dhcpGW,
		DHCPDNS:       *dhcpDNS,
		DHCPLease:     *dhcpLease,

		Logf: h.Logger,
	})

	if enabled["nfs"] {
		sup.Start("nfs", st.ServeNFS)
	}
	if enabled["nbd"] {
		for _, exp := range []pxe.Export{
			{Name: "root", Port: *nbdRootP, Path: *nbdRoot, RO: true},
			{Name: "live", Port: *nbdLiveP, Path: *nbdLive, RO: true},
			{Name: "data", Port: *nbdDataP, Path: *nbdData, RO: false},
		} {
			exp := exp
			// data.img (writable-слой старой NBD-схемы) на телефоне удалён;
			// не поднимаем экспорт на несуществующий файл — иначе держим
			// открытый fd на удалённый inode и отдаём по 10811 мусор.
			if _, err := os.Stat(exp.Path); err != nil {
				log.Printf("nbd-%s: %s недоступен (%v), экспорт выключен", exp.Name, exp.Path, err)
				continue
			}
			sup.Start("nbd-"+exp.Name, func() error { return st.ServeNBD(exp) })
		}
	}
	if enabled["dhcp"] {
		sup.Start("dhcp", st.ServeProxyDHCP)
	}
	if enabled["boot"] {
		sup.Start("boot", st.ServeBootServer)
	}
	if enabled["tftp"] {
		sup.Start("tftp", st.ServeTFTP)
	}
	if enabled["http"] {
		opts := web.Options{Root: *httpRoot, Port: *httpPort, Logf: h.Logger}
		sup.Start("http", func() error { return web.ServeStatic(opts) })
	}

	// Снимок для панели: счётчики живых NBD/NFS клиентов. Панель — другой
	// процесс, общего состояния у них нет.
	go publishState(ctx, filepath.Join(*runDir, "pxe.json"), h.Logger)

	<-ctx.Done()
	log.Printf("signal received, shutting down")
	sup.Wait(5 * time.Second)
}

// publishState обновляет run/pxe.json раз в две секунды: чаще незачем (панель
// опрашивает статус раз в 5 с), реже — и панель решит, что процесс упал.
func publishState(ctx context.Context, path string, logf func(string) *log.Logger) {
	lg := logf("pxe-state")
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		if err := pxe.WriteSnapshot(path); err != nil {
			lg.Printf("снимок %s: %v", path, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// parseAllow превращает -allow в CIDR-список. Пусто = всем.
func parseAllow(s string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, c := range strings.Split(s, ",") {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			return nil, fmt.Errorf("bad -allow entry %q: %w", c, err)
		}
		out = append(out, n)
	}
	return out, nil
}

// applyFilters реализует -only/-skip по карте сервисов.
func applyFilters(enabled map[string]bool, only, skip string) {
	if only != "" {
		for k := range enabled {
			enabled[k] = false
		}
		for _, name := range strings.Split(only, ",") {
			name = strings.TrimSpace(name)
			if _, ok := enabled[name]; !ok {
				fmt.Fprintf(os.Stderr, "unknown service %q\n", name)
				os.Exit(2)
			}
			enabled[name] = true
		}
	}
	for _, name := range strings.Split(skip, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if _, ok := enabled[name]; !ok {
			fmt.Fprintf(os.Stderr, "unknown service %q\n", name)
			os.Exit(2)
		}
		enabled[name] = false
	}
}
