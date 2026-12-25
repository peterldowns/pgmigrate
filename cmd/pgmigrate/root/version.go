package root

import (
	"github.com/spf13/cobra"

	"github.com/peterldowns/pgmigrate/cmd/pgmigrate/shared"
)

var versionCmd = &cobra.Command{ //nolint:gochecknoglobals
	Use:              "version",
	Short:            "Print the version of this binary",
	GroupID:          "ops",
	TraverseChildren: true,
	RunE: func(_ *cobra.Command, _ []string) error {
		logger, _, err := shared.State.Logger()
		if err != nil {
			return err
		}
		logger.Print(shared.VersionString())
		return nil
	},
}
