package main

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/change-fabric/moose/internal/accounts/connect"
	"github.com/change-fabric/moose/internal/config"
	"github.com/change-fabric/moose/internal/email/smtpimap"
	"github.com/change-fabric/moose/internal/tailnetdial"
)

// protonDialFunc is how proton accounts open TCP.
type protonDialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

// gatewayOnly limits d to the two configured gateway endpoints, so the Lambda's
// tailnet identity cannot be pointed at any other peer or port.
func gatewayOnly(p config.EmailProton, d tailnetdial.Dialer) (protonDialFunc, error) {
	allowed := map[string]bool{}
	for _, ep := range [][2]string{{p.IMAPHost, p.IMAPPort}, {p.SMTPHost, p.SMTPPort}} {
		if ep[0] == "" || ep[1] == "" {
			return nil, fmt.Errorf("email.proton.tailnet needs MOOSE_EMAIL_PROTON_{IMAP,SMTP}_{HOST,PORT}")
		}
		allowed[net.JoinHostPort(ep[0], ep[1])] = true
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !allowed[addr] {
			return nil, fmt.Errorf("%w: %s is not the configured gateway", tailnetdial.ErrTailnetUnavailable, addr)
		}
		return d.Dial(ctx, network, addr)
	}, nil
}

// buildProtonDialer returns the tailnet dialer for proton accounts, or nil when
// email.proton.tailnet is off. Nothing joins the tailnet here; the first dial
// does, once per warm container. The SSM client is built only when tailnet is
// on, so the flag-off path reads no AWS config.
func buildProtonDialer(p config.EmailProton, needAWS func() (aws.Config, error)) (protonDialFunc, error) {
	if !p.Tailnet {
		return nil, nil
	}
	if p.TailnetIDParam == "" || p.TailnetSecretParam == "" {
		return nil, fmt.Errorf("email.proton.tailnet needs MOOSE_EMAIL_PROTON_TAILNET_{ID,SECRET}_PARAM")
	}
	ac, err := needAWS()
	if err != nil {
		return nil, err
	}
	creds := tailnetdial.SSMCredentials(ssm.NewFromConfig(ac), p.TailnetIDParam, p.TailnetSecretParam)
	return gatewayOnly(p, tailnetdial.New(tailnetdial.NewTSNetFactory(creds), tailnetdial.Options{}))
}

// protonConnectDeps is where the Proton connect form reaches Bridge: the
// endpoints in config (email.proton.*), never anything the form posts. The
// security defaults to starttls, which is what Bridge speaks.
func protonConnectDeps(p config.EmailProton, dial protonDialFunc) (*connect.ProtonDeps, error) {
	port := func(name, v string) (int, error) {
		n, err := strconv.Atoi(v)
		if err != nil {
			return 0, fmt.Errorf("email.proton.%s %q is not a port number", name, v)
		}
		return n, nil
	}
	sec := func(v string) string {
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
			return v
		}
		return smtpimap.SecuritySTARTTLS
	}
	d := &connect.ProtonDeps{IMAPHost: p.IMAPHost, SMTPHost: p.SMTPHost, IMAPSecurity: sec(p.IMAPSecurity), SMTPSecurity: sec(p.SMTPSecurity), Dialer: dial}
	var err error
	if d.IMAPPort, err = port("imap_port", p.IMAPPort); err != nil {
		return nil, err
	}
	if d.SMTPPort, err = port("smtp_port", p.SMTPPort); err != nil {
		return nil, err
	}
	return d, nil
}
