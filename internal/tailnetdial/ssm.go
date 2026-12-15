package tailnetdial

import (
	"context"
	"fmt"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
)

// ParameterGetter is the slice of the SSM client the credentials need.
type ParameterGetter interface {
	GetParameter(ctx context.Context, in *ssm.GetParameterInput, opts ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
}

// SSMCredentials reads the two SecureString parameters (decrypted) and caches
// them for the life of the container, so a rejoin does not read again.
func SSMCredentials(c ParameterGetter, idParam, secretParam string) Credentials {
	var (
		mu         sync.Mutex
		id, secret string
	)
	return func(ctx context.Context) (string, string, error) {
		mu.Lock()
		defer mu.Unlock()
		if id != "" && secret != "" {
			return id, secret, nil
		}
		get := func(name string) (string, error) {
			out, err := c.GetParameter(ctx, &ssm.GetParameterInput{Name: aws.String(name), WithDecryption: aws.Bool(true)})
			if err != nil {
				return "", fmt.Errorf("ssm parameter %s: %w", name, err)
			}
			if out.Parameter == nil || out.Parameter.Value == nil {
				return "", fmt.Errorf("ssm parameter %s is empty", name)
			}
			return *out.Parameter.Value, nil
		}
		i, err := get(idParam)
		if err != nil {
			return "", "", err
		}
		s, err := get(secretParam)
		if err != nil {
			return "", "", err
		}
		id, secret = i, s
		return id, secret, nil
	}
}
