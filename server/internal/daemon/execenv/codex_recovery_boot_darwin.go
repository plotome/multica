package execenv

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

// Cache the kernel and hardware identities for this daemon process. Scope the
// hardware identity to recovery so the marker stores no raw hardware UUID.
var localCodexBoot = sync.OnceValue(func() codexRecoveryBoot {
	session, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return codexRecoveryBoot{}
	}
	bootID, err := uuid.Parse(session)
	if err != nil || bootID == uuid.Nil {
		return codexRecoveryBoot{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
	if err != nil {
		return codexRecoveryBoot{}
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), " = ")
		if key != `"IOPlatformUUID"` {
			continue
		}
		raw, err := strconv.Unquote(value)
		if err != nil {
			break
		}
		hostID, err := uuid.Parse(raw)
		if err == nil && hostID != uuid.Nil {
			return codexRecoveryBoot{Host: codexStateDigest("codex-recovery-host", hostID.String()), Session: bootID.String()}
		}
		break
	}
	return codexRecoveryBoot{}
})
