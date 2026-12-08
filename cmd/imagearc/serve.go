package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"

	"github.com/spf13/cobra"
)

func newServeCmd() *cobra.Command {
	var addr string

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve the ImageArc web UI",
		RunE: func(cmd *cobra.Command, args []string) error {
			s := newServer()
			mux := http.NewServeMux()
			s.routes(mux)

			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return fmt.Errorf("bad --addr %q: %w", addr, err)
			}
			s.loopback = isLoopbackHost(host)
			if !s.loopback {
				fmt.Fprintf(os.Stderr, "warning: serving on %s with no authentication; "+
					"anyone who can reach it can read and change image files this user can access\n", addr)
			}

			s.startWatching()    // live-index future changes
			go s.rescanSources() // catch changes made while offline

			url := "http://" + addr
			fmt.Printf("ImageArc serving at %s\n", url)
			go openBrowser(url)

			return http.ListenAndServe(addr, s.guard(mux))
		},
	}

	cmd.Flags().StringVar(&addr, "addr", "localhost:8733", "address to serve on")
	return cmd
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}
