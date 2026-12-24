package ops

import (
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/peterldowns/pgmigrate"
	"github.com/peterldowns/pgmigrate/cmd/pgmigrate/shared"
)

func registerIDCompletion(cmd *cobra.Command) {
	cmd.ValidArgsFunction = completeIDs
	if err := cmd.RegisterFlagCompletionFunc("id", completeIDs); err != nil {
		panic(err)
	}
}

func completeIDs(cmd *cobra.Command, args []string, prefix string) ([]string, cobra.ShellCompDirective) {
	const directive = cobra.ShellCompDirectiveNoFileComp
	flags := cmd.Flags()
	var selected []string
	if cmd == setChecksum {
		if len(args) != 0 || flags.Changed("id") {
			return nil, directive
		}
	} else {
		if all, _ := flags.GetBool("all"); all {
			return nil, directive
		}
		selected, _ = flags.GetStringArray("id")
	}

	state := shared.State
	if err := state.TryParse(); err != nil {
		return nil, directive
	}
	dir := state.Migrations()
	if !dir.IsSet() {
		return nil, directive
	}

	// Match Load's filename rules without reading SQL contents on every Tab.
	var ids []string
	err := fs.WalkDir(os.DirFS(dir.Value()), ".", func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			return nil
		}
		id := pgmigrate.IDFromFilename(entry.Name())
		if strings.HasPrefix(id, prefix) && !slices.Contains(args, id) && !slices.Contains(selected, id) {
			ids = append(ids, id)
		}
		return nil
	})
	if err != nil {
		return nil, directive
	}
	slices.Sort(ids)
	return slices.Compact(ids), directive
}
