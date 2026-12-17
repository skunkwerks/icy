package cmd

import (
	"strconv"

	"charm.land/lipgloss/v2/table"
	"github.com/skunkwerks/icy/pkg/access"
	"github.com/skunkwerks/icy/pkg/backend"
	"github.com/spf13/cobra"
)

func releaseCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "release",
		Aliases: []string{"releases"},
		Short:   "Manage release files",
		Long: `Manage the files attached to tags.

Files are uploaded over HTTP with an access token:

  curl -fsS -T FILE -H "Authorization: token $TOKEN" \
    https://HOST/REPOSITORY/releases/TAG/FILE`,
	}

	cmd.AddCommand(
		releaseListCommand(),
		releaseDeleteCommand(),
	)

	return cmd
}

func releaseListCommand() *cobra.Command {
	return &cobra.Command{
		Use:               "list REPOSITORY [TAG]",
		Aliases:           []string{"ls"},
		Short:             "List release files",
		Args:              cobra.RangeArgs(1, 2),
		PersistentPreRunE: requireRepo(access.ReadOnlyAccess),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			be := backend.FromContext(ctx)
			rr, _, err := repoFromContext(ctx)
			if err != nil {
				return err
			}

			assets, err := be.ReleaseAssets(ctx, rr)
			if err != nil {
				return err
			}

			t := table.New().Headers("Tag", "Name", "Size", "SHA256", "Commit")
			n := 0
			for _, a := range assets {
				if len(args) > 1 && a.Tag != args[1] {
					continue
				}
				t = t.Row(a.Tag, a.Name, strconv.FormatInt(a.Size, 10), a.SHA256, a.Commit)
				n++
			}
			if n == 0 {
				cmd.Println("No release files found")
				return nil
			}
			cmd.Println(t)
			return nil
		},
	}
}

func releaseDeleteCommand() *cobra.Command {
	return &cobra.Command{
		Use:               "delete REPOSITORY TAG [FILE]",
		Aliases:           []string{"remove", "rm", "del"},
		Short:             "Delete a release file, or every file of a release",
		Long:              "Delete one file of a release, or without FILE every file of the release. The tag itself is kept.",
		Args:              cobra.RangeArgs(2, 3),
		PersistentPreRunE: requireRepo(access.ReadWriteAccess),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			be := backend.FromContext(ctx)
			rr, _, err := repoFromContext(ctx)
			if err != nil {
				return err
			}

			if len(args) == 3 {
				return be.DeleteReleaseAsset(ctx, rr, args[1], args[2])
			}
			return be.DeleteRelease(ctx, rr, args[1])
		},
	}
}
