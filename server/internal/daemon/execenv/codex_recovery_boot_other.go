//go:build !darwin

package execenv

func localCodexBoot() codexRecoveryBoot { return codexRecoveryBoot{} }
