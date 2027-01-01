package main

import (
	"fmt"
	"net"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/BrandonDHaskell/RADAR/internal/match"
	"github.com/BrandonDHaskell/RADAR/internal/web"
)

var webPort int

var webCmd = &cobra.Command{
	Use:   "web",
	Short: "Review jobs, applications and contacts in your browser, on this computer only",
	Long: "Review jobs, applications and contacts in your browser, on this computer only.\n\n" +
		"Runs until interrupted. There is no login: anyone using this computer account can open the page, " +
		"so the server listens on 127.0.0.1 and cannot be reached from the network.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		profileHash := func() (string, error) {
			profile, err := match.LoadProfile(cfg.ProfilePath)
			if err != nil {
				return "", err
			}
			return profile.Hash, nil
		}
		if _, err := profileHash(); err != nil {
			return fmt.Errorf("loading profile: %w", err)
		}

		ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()

		pool, err := openDB(ctx)
		if err != nil {
			return err
		}
		defer pool.Close()

		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(webPort)))
		if err != nil {
			return fmt.Errorf("starting the web server (is another program using port %d? try --port): %w", webPort, err)
		}
		fmt.Printf("RADAR is running at http://%s (press Ctrl+C to stop)\n", l.Addr())
		return web.Serve(ctx, l, web.NewHandler(pool, profileHash))
	},
}

func init() {
	webCmd.Flags().IntVar(&webPort, "port", 8080, "port to listen on")
	rootCmd.AddCommand(webCmd)
}
