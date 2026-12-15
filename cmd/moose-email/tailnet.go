package main

import (
	"context"
	"fmt"
	"net"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/change-fabric/moose/internal/config"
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
