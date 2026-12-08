package cmd

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/cozy/cozy-stack/client/request"
	"github.com/spf13/cobra"
)

var flagSearchAll bool

var searchCmdGroup = &cobra.Command{
	Use:   "search <command>",
	Short: "Manage the server-side file search of instances",
	RunE: func(cmd *cobra.Command, args []string) error {
		return cmd.Usage()
	},
}

var searchEnableCmd = &cobra.Command{
	Use:   "enable [domain]",
	Short: "Turn the file search on for an instance, or all of them with --all",
	Long: `
cozy-stack search enable creates the search indices if needed, adds the trigger
that indexes the file changes of the instance, and pushes the first indexing
job, which indexes all the files of an instance that was never indexed.
`,
	Example: "$ cozy-stack search enable alice.cozy.localhost\n$ cozy-stack search enable --all",
	RunE: func(cmd *cobra.Command, args []string) error {
		ac := newAdminClient()
		if !flagSearchAll {
			if len(args) != 1 {
				return cmd.Usage()
			}
			return ac.SearchEnable(args[0])
		}
		if len(args) != 0 {
			return cmd.Usage()
		}
		list, err := ac.ListInstances()
		if err != nil {
			return err
		}
		failed := 0
		for _, inst := range list {
			domain := inst.Attrs.Domain
			if err := ac.SearchEnable(domain); err != nil {
				fmt.Fprintf(os.Stderr, "%s: %s\n", domain, err)
				failed++
				continue
			}
			fmt.Println(domain)
		}
		if failed > 0 {
			return fmt.Errorf("search is not enabled for %d of %d instances", failed, len(list))
		}
		return nil
	},
}

var searchResetCmd = &cobra.Command{
	Use:     "reset <domain>",
	Short:   "Index an instance again from the start",
	Example: "$ cozy-stack search reset alice.cozy.localhost",
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) != 1 {
			return cmd.Usage()
		}
		return newAdminClient().SearchReset(args[0])
	},
}

var searchRebuildCmd = &cobra.Command{
	Use:   "rebuild",
	Short: "Delete the search indices, create them again from the config, and reset the instances",
	Long: `
cozy-stack search rebuild deletes the search indices and creates them again,
for example after a change of search.opensearch.shards. Then it resets the
instances that have the search trigger: the search misses their files until
their indexing job has run.

The indices take the settings that the stack behind the admin API loaded at
startup: restart every stack with the new config first.
`,
	Example: "$ cozy-stack search rebuild",
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) != 0 {
			return cmd.Usage()
		}
		if !flagForce {
			fmt.Print(`The search indices will be deleted, and the search will miss files until
the instances are indexed again. Type "rebuild" to confirm: `)
			answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
			if err != nil {
				return err
			}
			if strings.TrimSpace(answer) != "rebuild" {
				return errors.New("Aborted")
			}
		}
		ac := newAdminClient()
		if err := ac.SearchRecreate(); err != nil {
			return err
		}
		// Listed after the recreate: an instance created since indexes into
		// the new indices by itself.
		list, err := ac.ListInstances()
		if err != nil {
			return fmt.Errorf("the indices are recreated, but the instances are not listed, run the rebuild again: %w", err)
		}
		failed := 0
		for _, inst := range list {
			domain := inst.Attrs.Domain
			status, err := ac.SearchStatus(domain)
			if err == nil && status["trigger"] != true {
				continue // search is off for this instance
			}
			if err == nil {
				err = ac.SearchReset(domain)
			}
			var reqErr *request.Error
			if errors.As(err, &reqErr) && reqErr.Title == http.StatusText(http.StatusNotFound) {
				continue // destroyed since the list
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s: %s\n", domain, err)
				failed++
				continue
			}
			fmt.Println(domain)
		}
		if failed > 0 {
			return fmt.Errorf("the indices are recreated, but %d instances are not reset: run cozy-stack search reset for each of them", failed)
		}
		return nil
	},
}

var searchStatusCmd = &cobra.Command{
	Use:     "status <domain>",
	Short:   "Show if the search trigger exists, and the last change indexed",
	Example: "$ cozy-stack search status alice.cozy.localhost",
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) != 1 {
			return cmd.Usage()
		}
		status, err := newAdminClient().SearchStatus(args[0])
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(status)
	},
}

func init() {
	searchEnableCmd.Flags().BoolVar(&flagSearchAll, "all", false, "Enable search for all the instances")
	searchCmdGroup.AddCommand(searchEnableCmd)
	searchCmdGroup.AddCommand(searchResetCmd)
	searchRebuildCmd.Flags().BoolVar(&flagForce, "force", false, "Rebuild without asking for confirmation")
	searchCmdGroup.AddCommand(searchRebuildCmd)
	searchCmdGroup.AddCommand(searchStatusCmd)
	RootCmd.AddCommand(searchCmdGroup)
}
