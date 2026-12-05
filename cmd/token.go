package cmd

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/tcurvelo/akhq-cli/internal/akhq"
)

func newTokenCmd(client *akhq.Client) *cobra.Command {
	return &cobra.Command{
		Use:   "token",
		Short: "Log in and print AKHQ_TOKEN=<jwt>, for export",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			// the root hook already logged in; an empty token means no JWT came back
			if client.Token == "" {
				return errors.New("login returned no JWT; check AKHQ_USER and AKHQ_PASS")
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "AKHQ_TOKEN=%s\n", client.Token)
			return err
		},
	}
}
