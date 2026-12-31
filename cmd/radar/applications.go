package main

import (
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/BrandonDHaskell/RADAR/internal/store"
)

var applicationsAll bool

var applicationsCmd = &cobra.Command{
	Use:   "applications",
	Short: "List applications and their ids",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		pool, err := openDB(ctx)
		if err != nil {
			return err
		}
		defer pool.Close()

		applications, err := store.ListApplications(ctx, pool, applicationsAll)
		if err != nil {
			return err
		}
		if len(applications) == 0 {
			fmt.Println("no applications found")
			return nil
		}

		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tPOSTING\tCOMPANY\tTITLE\tSTATUS\tAPPLIED\tFOLLOW-UP")
		for _, a := range applications {
			applied := "-"
			if a.AppliedAt != nil {
				applied = a.AppliedAt.Local().Format(time.DateOnly)
			}
			// A DATE column has no time zone, so converting it to local time
			// could shift it by a day.
			followUp := "-"
			if a.NextFollowUpDate != nil {
				followUp = a.NextFollowUpDate.Format(time.DateOnly)
			}
			fmt.Fprintf(w, "%d\t%d\t%s\t%s\t%s\t%s\t%s\n",
				a.ID, a.PostingID, a.CompanyName, a.PostingTitle, a.Status, applied, followUp)
		}
		return w.Flush()
	},
}

func init() {
	applicationsCmd.Flags().BoolVar(&applicationsAll, "all", false, "include closed and withdrawn applications")
	rootCmd.AddCommand(applicationsCmd)
}
