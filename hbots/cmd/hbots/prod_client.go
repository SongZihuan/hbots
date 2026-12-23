package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/SongZihuan/hbots/hbots/internal/client/httpapi"
)

type prodClientFlags struct {
	URL     string
	Token   string
	Timeout time.Duration
}

func newProdClientCmd() *cobra.Command {
	flags := &prodClientFlags{
		URL:     envOrTrim("BOTGATE_URL", httpapi.DefaultBaseURL),
		Timeout: httpapi.DefaultTimeout,
	}
	cmd := &cobra.Command{
		Use:   "client",
		Short: "Call a running BotGate HTTP API for ops scripts and agents",
	}
	cmd.PersistentFlags().StringVar(&flags.URL, "url", flags.URL, "BotGate server URL (env: BOTGATE_URL)")
	cmd.PersistentFlags().StringVar(&flags.Token, "token", "", "Agent token (env: BOTGATE_TOKEN)")
	cmd.PersistentFlags().DurationVar(&flags.Timeout, "timeout", flags.Timeout, "HTTP client timeout")
	cmd.AddCommand(newClientHealthCmd(flags), newClientExecuteCmd(flags, true), newClientExecuteCmd(flags, false))
	return cmd
}

func newClientHealthCmd(flags *prodClientFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "health",
		Short: "Check server liveness (GET /healthz)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c := flags.client(cmd)
			resp, err := c.Healthz(cmd.Context())
			return writeClientResult(cmd, flags.resolvedToken(cmd), resp, err)
		},
	}
}

func newClientExecuteCmd(flags *prodClientFlags, isQuery bool) *cobra.Command {
	use, short := "command", "Execute a Command pipeline (POST /v1/command)"
	if isQuery {
		use, short = "query", "Execute a Query pipeline (POST /v1/query)"
	}
	var input, inputFile string
	cmd := &cobra.Command{
		Use:   use + " <pipeline>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			token := flags.resolvedToken(cmd)
			if token == "" {
				return fmt.Errorf("missing token: provide --token or BOTGATE_TOKEN")
			}
			inputs, err := parseJSONInputs(input, inputFile)
			if err != nil {
				return err
			}
			c := flags.client(cmd)
			var resp *httpapi.Response
			if isQuery {
				resp, err = c.Query(cmd.Context(), args[0], inputs)
			} else {
				resp, err = c.Command(cmd.Context(), args[0], inputs)
			}
			return writeClientResult(cmd, token, resp, err)
		},
	}
	cmd.Flags().StringVar(&input, "input", "", "Pipeline inputs as a JSON object")
	cmd.Flags().StringVar(&inputFile, "input-file", "", "Path to a JSON object file of pipeline inputs")
	return cmd
}

func (f *prodClientFlags) resolvedToken(cmd *cobra.Command) string {
	if cmd != nil {
		if flag := cmd.Flag("token"); flag != nil && flag.Changed {
			return strings.TrimSpace(f.Token)
		}
	}
	return strings.TrimSpace(os.Getenv("BOTGATE_TOKEN"))
}

func (f *prodClientFlags) client(cmd *cobra.Command) *httpapi.Client {
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = httpapi.DefaultTimeout
	}
	return httpapi.New(httpapi.Config{
		BaseURL: strings.TrimSpace(f.URL),
		Token:   f.resolvedToken(cmd),
		Timeout: timeout,
	})
}

func parseJSONInputs(raw, file string) (map[string]any, error) {
	raw, file = strings.TrimSpace(raw), strings.TrimSpace(file)
	if raw != "" && file != "" {
		return nil, fmt.Errorf("use either --input or --input-file, not both")
	}
	if file != "" {
		body, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read --input-file: %w", err)
		}
		raw = strings.TrimSpace(string(body))
	}
	if raw == "" {
		return map[string]any{}, nil
	}
	var inputs map[string]any
	if err := json.Unmarshal([]byte(raw), &inputs); err != nil {
		return nil, fmt.Errorf("invalid JSON input: expected a JSON object")
	}
	if inputs == nil {
		return nil, fmt.Errorf("invalid JSON input: expected a JSON object")
	}
	return inputs, nil
}

func writeClientResult(cmd *cobra.Command, token string, resp *httpapi.Response, err error) error {
	if resp != nil {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), redactSecret(clientJSONBody(resp), token))
	}
	if err != nil {
		return fmt.Errorf("%s", redactSecret(err.Error(), token))
	}
	if resp != nil && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		return fmt.Errorf("server returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func clientJSONBody(resp *httpapi.Response) string {
	body := strings.TrimSpace(string(resp.Body))
	if body == "" {
		return "{}"
	}
	if json.Valid([]byte(body)) {
		return body
	}
	wrapped, err := json.Marshal(map[string]any{"status_code": resp.StatusCode, "body": body})
	if err != nil {
		return `{"error":"non-json response"}`
	}
	return string(wrapped)
}

func redactSecret(s, secret string) string {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "<redacted>")
}

func envOrTrim(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
