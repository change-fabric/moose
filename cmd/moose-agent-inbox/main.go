// Command moose-agent-inbox is the shared agent inbox Lambda, served from a
// Lambda Function URL. It reads one HMAC signing secret per party from Secrets
// Manager at cold start.
//
// Environment:
//
//	INBOX_TABLE          DynamoDB table name
//	INBOX_TOKEN_SECRETS  comma list of party=secret-id, e.g. patrick=moose/agent-inbox/secret/patrick
//	INBOX_POLICY         JSON agentinbox.Policy (read and doc_write allow-lists)
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"

	"github.com/change-fabric/moose/internal/agentinbox"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	h, err := build(context.Background(), log)
	if err != nil {
		log.Error("moose-agent-inbox start", "err", err)
		os.Exit(1)
	}
	lambda.Start(httpadapter.NewV2(h).ProxyWithContext)
}

func build(ctx context.Context, log *slog.Logger) (*agentinbox.Handler, error) {
	table := os.Getenv("INBOX_TABLE")
	if table == "" {
		return nil, fmt.Errorf("INBOX_TABLE is not set")
	}
	specs, err := parseSecrets(os.Getenv("INBOX_TOKEN_SECRETS"))
	if err != nil {
		return nil, err
	}
	var policy agentinbox.Policy
	if err := json.Unmarshal([]byte(os.Getenv("INBOX_POLICY")), &policy); err != nil {
		return nil, fmt.Errorf("INBOX_POLICY: %w", err)
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, err
	}
	sm := secretsmanager.NewFromConfig(cfg)
	tokens := map[string]string{}
	for party, id := range specs {
		out, err := sm.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(id)})
		if err != nil {
			// A party whose secret has no value yet simply cannot sign in.
			log.Warn("token secret unavailable", "party", party)
			continue
		}
		tokens[party] = strings.TrimSpace(aws.ToString(out.SecretString))
	}
	store := &agentinbox.Dynamo{Client: dynamodb.NewFromConfig(cfg), Table: table}
	return agentinbox.New(store, tokens, policy, log), nil
}

func parseSecrets(v string) (map[string]string, error) {
	out := map[string]string{}
	for _, pair := range strings.Split(v, ",") {
		party, id, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok || party == "" || id == "" {
			return nil, fmt.Errorf("INBOX_TOKEN_SECRETS: bad entry %q", pair)
		}
		out[party] = id
	}
	return out, nil
}
