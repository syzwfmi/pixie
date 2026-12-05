package panel

import "testing"

func TestShellGuard(t *testing.T) {
	guarded := []string{
		"rm -rf /",
		"rm -rf /*",
		"rm -rf / --no-preserve-root",
		"rm -rf ~",
		"rm -rf ~/*",
		"rm -rf $HOME",
		"rm -rf ${HOME}",
		"rm -rf /var",
		"rm -rf /var/",
		"rm -rf /var/*",
		"rm -rf /var/jb",
		"rm -rf //var//jb",
		"rm -Rf /var/mobile",
		"rm -fr /private",
		"rm -rf .",
		"rm --recursive --force /System",
		"sudo rm -rf /",
		"echo hi; rm -rf /",
		"dd if=/dev/zero of=/dev/disk0",
		"mkfs.ext4 /dev/disk0",
		"diskutil eraseDisk APFS x /dev/disk0",
		"find / -delete",
		"find / -exec rm -rf {} \\;",
		"reboot",
		"sudo shutdown -h now",
		"launchctl reboot",
		"chmod -R 777 /",
		"chmod -R 755 /var",
		"sudo chown -R root:wheel /var/mobile",
		"chown --recursive root /System",
		"chgrp -R wheel /Library",
		"mv /var /tmp/x",
		"mv /System /tmp",
		"sudo mv ~ /tmp",
	}
	for _, cmd := range guarded {
		if got := shellGuardReason(cmd + "\n"); got == "" {
			t.Errorf("%q: guard не сработал", cmd)
		}
	}

	allowed := []string{
		"",
		"ls -la",
		"rm -rf /var/mobile/pixie/logs",
		"rm -rf ./build",
		"rm -rf node_modules",
		"rm -rf ~/Library/Caches",
		"rm /var/mobile/pixie/logs/pixie-panel.log",
		"rm -r ./tmp",
		"df -h",
		"grep -i reboot /var/log/system.log",
		"cat /var/mobile/pixie/logs/pixie-panel.log",
		"launchctl list | grep pixie",
		"find /var/mobile/pixie -name '*.log'",
		"ssh win hostname",
		"echo reboot",
		"mount",
		"chmod -R 755 ./build",
		"chmod 644 /var/mobile/pixie/logs/pixie-panel.log",
		"chown -R mobile:mobile /var/mobile/pixie/vault",
		"chmod -R u+w .",
		"mv /tmp/x /var/mobile/pixie/run/",
		"mv ./build ./dist",
	}
	for _, cmd := range allowed {
		if got := shellGuardReason(cmd + "\n"); got != "" {
			t.Errorf("%q: guard сработал зря (%s)", cmd, got)
		}
	}
}

func TestShellGuardReasonText(t *testing.T) {
	if got := shellGuardReason("rm -rf /\n"); got != "rm -r по /" {
		t.Errorf("reason = %q", got)
	}
	if got := shellGuardReason("dd if=/dev/zero of=/dev/disk0\n"); got == "" {
		t.Error("dd: пустая причина")
	}
}

// Строка с несколькими командами должна ловить опасную не на первом месте.
func TestShellGuardCompound(t *testing.T) {
	if shellGuardReason("cd /tmp && rm -rf /\n") == "" {
		t.Error("rm после && не поймали")
	}
	if shellGuardReason("ls /var/mobile | grep pixie\n") != "" {
		t.Error("обычный конвейер посчитали опасным")
	}
}
