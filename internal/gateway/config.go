package gateway

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the gateway's process configuration, read from the environment.
// The gateway holds no Bridge credential: moose-email still sends it.
type Config struct {
	Options
	Hostname   string
	StateDir   string
	AuthKey    string
	StatusAddr string
}

// LoadConfig reads MOOSE_GATEWAY_* and the PROTON_BRIDGE_{IMAP,SMTP}_{HOST,PORT}
// names. readFile fetches the auth key file when MOOSE_GATEWAY_TS_AUTHKEY_FILE
// is set.
func LoadConfig(getenv func(string) string, readFile func(string) ([]byte, error)) (Config, error) {
	var c Config
	var errs []string
	num := func(name string, def int) int {
		v := getenv(name)
		if v == "" {
			return def
		}
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			errs = append(errs, name+" must be a positive integer")
			return def
		}
		return n
	}
	dur := func(name string, def time.Duration) time.Duration {
		v := getenv(name)
		if v == "" {
			return def
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			errs = append(errs, name+" must be a positive duration")
			return def
		}
		return d
	}
	host := getenv("PROTON_BRIDGE_IMAP_HOST")
	if smtp := getenv("PROTON_BRIDGE_SMTP_HOST"); smtp != "" && host != "" && smtp != host {
		errs = append(errs, "PROTON_BRIDGE_IMAP_HOST and PROTON_BRIDGE_SMTP_HOST must match: one Bridge")
	}
	if host == "" {
		host = getenv("PROTON_BRIDGE_SMTP_HOST")
	}
	c.UpstreamHost = host // empty takes host.docker.internal
	c.IMAPPort = num("PROTON_BRIDGE_IMAP_PORT", 1143)
	c.SMTPPort = num("PROTON_BRIDGE_SMTP_PORT", 1025)
	c.MaxIMAP = num("MOOSE_GATEWAY_MAX_IMAP", 3)
	c.MaxSMTP = num("MOOSE_GATEWAY_MAX_SMTP", 2)
	c.Idle = dur("MOOSE_GATEWAY_IDLE", 5*time.Minute)
	c.Total = dur("MOOSE_GATEWAY_TOTAL", 30*time.Minute)
	c.AllowedTag = "tag:moose-lambda"
	c.Hostname = getenv("MOOSE_GATEWAY_HOSTNAME")
	if c.Hostname == "" {
		c.Hostname = "moose-gateway"
	}
	c.StateDir = getenv("MOOSE_GATEWAY_STATE_DIR")
	if c.StateDir == "" {
		c.StateDir = "/data/tsnet"
	}
	c.StatusAddr = getenv("MOOSE_GATEWAY_STATUS_ADDR")
	if c.StatusAddr == "" {
		c.StatusAddr = "127.0.0.1:8080"
	}
	if !LoopbackAddr(c.StatusAddr) {
		errs = append(errs, "MOOSE_GATEWAY_STATUS_ADDR must be a loopback ip:port")
	}
	c.AuthKey = strings.TrimSpace(getenv("MOOSE_GATEWAY_TS_AUTHKEY"))
	if f := getenv("MOOSE_GATEWAY_TS_AUTHKEY_FILE"); f != "" {
		b, err := readFile(f)
		if err != nil {
			errs = append(errs, "cannot read MOOSE_GATEWAY_TS_AUTHKEY_FILE")
		} else {
			c.AuthKey = strings.TrimSpace(string(b))
		}
	}
	if len(errs) > 0 {
		return c, fmt.Errorf("gateway config: %s", strings.Join(errs, "; "))
	}
	return c, nil
}

// ReadFile is os.ReadFile, named so main can pass it.
var ReadFile = os.ReadFile
