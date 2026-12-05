package tailscale

import (
	"fmt"
	"strconv"
	"strings"
)

// BootstrapParams parameterizes Tailscale container onboarding scripts.
type BootstrapParams struct {
	Hostname        string   `json:"hostname"`
	Provider        string   `json:"provider"`
	AuthKey         string   `json:"-"` // Never expose real keys in preview payloads.
	Tags            []string `json:"tags"`
	SOCKS5Port      int      `json:"socks5_port"`
	HTTPProxyPort   int      `json:"http_proxy_port"`
	PreferUserspace bool     `json:"prefer_userspace"`
	AcceptDNS       bool     `json:"accept_dns"`
}

func normalizeParams(p BootstrapParams) BootstrapParams {
	if strings.TrimSpace(p.Hostname) == "" {
		p.Hostname = "gpufleet-worker"
	}
	if p.SOCKS5Port <= 0 {
		p.SOCKS5Port = 1055
	}
	if p.HTTPProxyPort <= 0 {
		p.HTTPProxyPort = 1056
	}
	if len(p.Tags) == 0 {
		p.Tags = []string{"tag:homelab"}
	}
	return p
}

// sanitizeShellToken strips quotes/control characters for safe POSIX single-quoted insertion.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// RenderBootstrapScript renders a container-safe Linux bootstrap shell script using userspace-networking
// whenever `/dev/net/tun` is absent or PreferUserspace is set.
func RenderBootstrapScript(p BootstrapParams, previewOnly bool) string {
	p = normalizeParams(p)
	authKey := "<ONE_TIME_EPHEMERAL_AUTHKEY>"
	if !previewOnly && strings.TrimSpace(p.AuthKey) != "" {
		authKey = p.AuthKey
	}

	tagsFlag := ""
	if len(p.Tags) > 0 {
		tagsFlag = "--advertise-tags=" + shellQuote(strings.Join(p.Tags, ","))
	}
	acceptDNS := "--accept-dns=false"
	if p.AcceptDNS {
		acceptDNS = "--accept-dns=true"
	}

	var b strings.Builder
	b.WriteString("#!/usr/bin/env bash\n")
	b.WriteString("set -euo pipefail\n")
	b.WriteString("TS_SOCKET=/tmp/gpufleet-tailscaled.sock\n")
	b.WriteString("TS_STATE=/tmp/gpufleet-tailscale.state\n")
	b.WriteString("TS_LOG=/tmp/gpufleet-tailscaled.log\n")
	b.WriteString("SOCKS5_ADDR=" + shellQuote(fmt.Sprintf("127.0.0.1:%d", p.SOCKS5Port)) + "\n")
	b.WriteString("HTTP_PROXY_ADDR=" + shellQuote(fmt.Sprintf("127.0.0.1:%d", p.HTTPProxyPort)) + "\n")
	b.WriteString("TS_HOSTNAME=" + shellQuote(p.Hostname) + "\n")
	b.WriteString("TS_AUTHKEY=" + shellQuote(authKey) + "\n\n")

	b.WriteString("if ! command -v tailscaled >/dev/null 2>&1 || ! command -v tailscale >/dev/null 2>&1; then\n")
	b.WriteString("  echo '[gpufleet] installing tailscale binary...'\n")
	b.WriteString("  curl -fsSL https://tailscale.com/install.sh | sh\n")
	b.WriteString("fi\n\n")

	if p.PreferUserspace {
		b.WriteString("TUN_MODE=userspace-networking\n")
	} else {
		b.WriteString("if [ -c /dev/net/tun ] && [ -w /dev/net/tun ]; then\n")
		b.WriteString("  TUN_MODE=kernel\n")
		b.WriteString("else\n")
		b.WriteString("  TUN_MODE=userspace-networking\n")
		b.WriteString("fi\n\n")
	}

	b.WriteString("pkill -f gpufleet-tailscaled.sock >/dev/null 2>&1 || true\n")
	b.WriteString("if [ \"$TUN_MODE\" = \"userspace-networking\" ]; then\n")
	b.WriteString("  nohup tailscaled --tun=userspace-networking --socks5-server=\"$SOCKS5_ADDR\" --outbound-http-proxy-listen=\"$HTTP_PROXY_ADDR\" --state=\"$TS_STATE\" --socket=\"$TS_SOCKET\" >\"$TS_LOG\" 2>&1 &\n")
	b.WriteString("else\n")
	b.WriteString("  nohup tailscaled --state=\"$TS_STATE\" --socket=\"$TS_SOCKET\" >\"$TS_LOG\" 2>&1 &\n")
	b.WriteString("fi\n\n")

	b.WriteString("for _ in $(seq 1 20); do\n")
	b.WriteString("  if [ -S \"$TS_SOCKET\" ]; then break; fi\n")
	b.WriteString("  sleep 0.5\n")
	b.WriteString("done\n\n")

	upCmd := fmt.Sprintf(
		"tailscale --socket=\"$TS_SOCKET\" up --authkey=\"$TS_AUTHKEY\" --hostname=\"$TS_HOSTNAME\" %s %s",
		acceptDNS,
		tagsFlag,
	)
	b.WriteString(strings.TrimSpace(upCmd) + "\n")
	b.WriteString("TS_IP=$(tailscale --socket=\"$TS_SOCKET\" ip -4 | head -n1)\n")
	b.WriteString("echo \"TAILSCALE_READY hostname=$TS_HOSTNAME ip=$TS_IP mode=$TUN_MODE socks5=$SOCKS5_ADDR http=$HTTP_PROXY_ADDR\"\n")
	return b.String()
}

// RenderColabPythonBootstrap wraps RenderBootstrapScript as self-contained Python for `colab exec -s <session>`.
func RenderColabPythonBootstrap(p BootstrapParams, previewOnly bool) string {
	script := RenderBootstrapScript(p, previewOnly)
	var b strings.Builder
	b.WriteString("import subprocess, tempfile\n")
	b.WriteString(fmt.Sprintf("script = %s\n", strconv.Quote(script)))
	b.WriteString("with tempfile.NamedTemporaryFile('w', suffix='.sh', delete=False) as f:\n")
	b.WriteString("    f.write(script)\n")
	b.WriteString("    path = f.name\n")
	b.WriteString("proc = subprocess.run(['bash', path], check=True, text=True)\n")
	return b.String()
}
