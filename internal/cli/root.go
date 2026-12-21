package cli

import (
	"github.com/daviribeiro/kura/internal/config"
	"github.com/spf13/cobra"
)

// Version is the Kura CLI and daemon version.
var Version = "0.1.0"

type rootOptions struct {
	configPath string
}

// NewRootCmd constructs the root kura Cobra command and registers all subcommands.
func NewRootCmd() *cobra.Command {
	opts := &rootOptions{}

	cmd := &cobra.Command{
		Use:          "kura",
		Short:        "Kura file sync & encrypted backup daemon",
		Version:      Version,
		SilenceUsage: true,
	}

	cmd.PersistentFlags().StringVar(&opts.configPath, "config", config.DefaultConfigPath(), "path to config file")

	cmd.AddCommand(
		newInitCmd(opts),
		newKeygenCmd(),
		newValidateCmd(opts),
		newSyncCmd(opts),
		newRestoreCmd(opts),
		newLsCmd(opts),
		newVerifyCmd(opts),
		newPruneCmd(opts),
		newGCCmd(opts),
		newDaemonCmd(opts),
		newUICmd(opts),
		newStatusCmd(opts),
		newServiceCmd(opts),
	)

	return cmd
}

// Execute runs the root CLI command.
func Execute() error {
	return NewRootCmd().Execute()
}
