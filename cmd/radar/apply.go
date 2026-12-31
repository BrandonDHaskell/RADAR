package main

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/BrandonDHaskell/RADAR/internal/store"
)

var (
	applyResumeVariant string
	applyCoverLetter   bool
	applyFollowUp      string
	applyReopen        bool
)

var applyCmd = &cobra.Command{
	Use:   "apply <posting_id>",
	Short: "Mark a posting applied",
	Long: "Mark a posting applied.\n\n" +
		"Re-running this on the same posting updates only the flags you pass and keeps everything else.",
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		postingID, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			return fmt.Errorf("invalid posting id %q: %w", args[0], err)
		}

		in := store.ApplyInput{PostingID: postingID, Reopen: applyReopen}
		if cmd.Flags().Changed("resume-variant") {
			in.ResumeVariant = &applyResumeVariant
		}
		if cmd.Flags().Changed("cover-letter") {
			in.UsedCoverLetter = &applyCoverLetter
		}
		switch applyFollowUp {
		case "":
		case "none":
			in.ClearFollowUp = true
		default:
			t, err := time.Parse("2006-01-02", applyFollowUp)
			if err != nil {
				return fmt.Errorf("invalid --follow-up date %q, want YYYY-MM-DD or none: %w", applyFollowUp, err)
			}
			in.FollowUpDate = &t
		}

		ctx := cmd.Context()
		pool, err := openDB(ctx)
		if err != nil {
			return err
		}
		defer pool.Close()

		a, err := store.ApplyToPosting(ctx, pool, in)
		if errors.Is(err, store.ErrApplicationClosed) {
			return fmt.Errorf("posting %d: %w (pass --reopen to reopen it)", postingID, err)
		}
		if err != nil {
			return err
		}

		fmt.Printf("application %d: posting %d -> %s\n", a.ID, a.PostingID, a.Status)
		return nil
	},
}

func init() {
	applyCmd.Flags().StringVar(&applyResumeVariant, "resume-variant", "", "which role-specific resume/view was used")
	applyCmd.Flags().BoolVar(&applyCoverLetter, "cover-letter", false, "a cover letter was used")
	applyCmd.Flags().StringVar(&applyFollowUp, "follow-up", "", "next follow-up date (YYYY-MM-DD), or none to clear it")
	applyCmd.Flags().BoolVar(&applyReopen, "reopen", false, "reopen the application if it was closed")
	rootCmd.AddCommand(applyCmd)
}
