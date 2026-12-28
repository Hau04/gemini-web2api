package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/ikhsan3adi/gemini-web2api/internal/config"
	"github.com/ikhsan3adi/gemini-web2api/internal/models"
	"github.com/ikhsan3adi/gemini-web2api/internal/server"
)

var Version = "dev"

func resolveVersion() string {
	if Version != "" && Version != "dev" {
		return Version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return Version
}

func main() {
	currentVersion := resolveVersion()

	portFlag := flag.Int("port", 0, "Server port")
	configFlag := flag.String("config", "", "Config file path")
	cookieFlag := flag.String("cookie-file", "", "Cookie file path")
	accountsDirFlag := flag.String("accounts-dir", "", "Directory storing isolated per-account data (default: <cookie-dir>/accounts)")
	proxyFlag := flag.String("proxy", "", "HTTP proxy URL")
	impersonateFlag := flag.String("impersonate", "", "TLS impersonation profile")
	baseURLFlag := flag.String("base-url", "", "Upstream Gemini base URL (e.g. https://gemini.google.com or https://vertexaisearch.cloud.google.com)")
	toolModelFlag := flag.String("tool-model", "", "Model used for tool-enabled requests (e.g. gemini-4-hydrogen) so agent tool calls stay local")
	bridgeCooldownFlag := flag.Int("bridge-cooldown", -1, "Minimum milliseconds between consecutive bridge requests (-1 uses config default)")
	versionFlag := flag.Bool("version", false, "Show version")
	flag.Parse()

	if *versionFlag {
		fmt.Printf("gemini-web2api %s\n", currentVersion)
		os.Exit(0)
	}

	configPath := *configFlag
	if configPath == "" {
		configPath = os.Getenv("GEMINI_WEB2API_CONFIG")
	}
	if configPath == "" {
		configPath = config.Find()
	}

	cfg, err := config.Load(configPath)
	if err != nil && configPath != "" {
		log.Printf("Warning: failed to load config from %s: %v", configPath, err)
	}

	if *portFlag != 0 {
		cfg.Port = *portFlag
	}
	if *cookieFlag != "" {
		cfg.CookieFile = *cookieFlag
	}
	if *accountsDirFlag != "" {
		cfg.AccountsDir = *accountsDirFlag
	}
	if *proxyFlag != "" {
		cfg.Proxy = *proxyFlag
	}
	if *impersonateFlag != "" {
		cfg.Impersonate = *impersonateFlag
	}
	if *baseURLFlag != "" {
		cfg.BaseURL = *baseURLFlag
	}
	if *toolModelFlag != "" {
		cfg.ToolModel = *toolModelFlag
	} else if envToolModel := strings.TrimSpace(os.Getenv("GEMINI_TOOL_MODEL")); envToolModel != "" {
		cfg.ToolModel = envToolModel
	}
	if *bridgeCooldownFlag >= 0 {
		cfg.BridgeMinIntervalMs = *bridgeCooldownFlag
	}

	// Persist anti-ban pacing counters & 429 cooldown across restarts when running the server binary
	// (disable explicitly via "bridge_pacing_state_file": "off" or "none").
	lowerPacingPath := strings.ToLower(strings.TrimSpace(cfg.BridgePacingStateFile))
	if lowerPacingPath == "off" || lowerPacingPath == "none" {
		cfg.BridgePacingStateFile = ""
	} else if lowerPacingPath == "" {
		if configPath != "" {
			cfg.BridgePacingStateFile = filepath.Join(filepath.Dir(configPath), ".bridge_pacing_state.json")
		} else {
			cfg.BridgePacingStateFile = ".bridge_pacing_state.json"
		}
	}

	app := server.New(cfg, currentVersion)

	// Blocking BL refresh at startup - never fail boot on error.
	if newBL, changed, blErr := app.Gem.UpdateBLIfNeeded(); blErr != nil {
		log.Printf("BL auto-update failed (non-fatal): %v", blErr)
	} else if changed {
		log.Printf("BL auto-updated: %s -> %s", cfg.GeminiBL, newBL)
	}

	app.Gem.EnsureModelsDiscovered()
	if d := app.Gem.DiscoveredModels(); len(d) > 0 {
		log.Printf("Discovered %d account models via otAQ7b", len(d))
	}

	modelKeys := make([]string, 0, len(models.MODELS))
	for k := range models.MODELS {
		modelKeys = append(modelKeys, k)
	}

	cookieStatus := "none (anonymous)"
	if cfg.CookieFile != "" {
		cookieStatus = fmt.Sprintf("yes (%s)", cfg.CookieFile)
	}

	proxyStatus := cfg.Proxy
	if proxyStatus == "" {
		proxyStatus = "system env"
	}

	impersonateStatus := cfg.Impersonate
	if impersonateStatus == "" {
		impersonateStatus = "none (stdlib)"
	}

	temporaryStatus := "no"
	if cfg.TemporaryChats {
		temporaryStatus = "yes"
	}

	fmt.Printf("gemini-web2api %s\n", currentVersion)
	fmt.Printf("  Listening:   http://%s:%d\n", cfg.Host, cfg.Port)
	fmt.Printf("  Base URL:    http://localhost:%d/v1\n", cfg.Port)
	fmt.Printf("  Account GUI: http://localhost:%d/ui\n", cfg.Port)
	if app.Accounts != nil && app.Accounts.Count() > 0 {
		fmt.Printf("  Accounts:    default + %d isolated account(s) (use /a/<id>/v1)\n", app.Accounts.Count())
	}
	fmt.Printf("  Upstream:    %s\n", cfg.BaseURL)
	fmt.Printf("  Models:      %s\n", strings.Join(modelKeys, ", "))
	fmt.Printf("  Cookie:      %s\n", cookieStatus)
	fmt.Printf("  Proxy:       %s\n", proxyStatus)
	fmt.Printf("  Impersonate: %s\n", impersonateStatus)
	fmt.Printf("  Temporary:   %s\n", temporaryStatus)
	if cfg.ToolModel != "" {
		fmt.Printf("  Tool model:  %s (tool-enabled requests)\n", cfg.ToolModel)
	}
	if app.AWSQuick != nil && app.AWSQuick.Enabled() {
		fmt.Printf("  AWS Quick:   %s (models: %s)\n", app.AWSQuick.URL, app.AWSQuick.Prefix+"*")
	}
	if app.Gem.UsesDiscoveryEngine() {
		attachments := "text-inline fallback only — attach one file in the Gemini Enterprise tab once, or set discovery_engine_upload_endpoint"
		switch {
		case app.Gem.HasDiscoveryUploadTemplate():
			attachments = "captured upload template (discovery_upload_template.json)"
		case cfg.DiscoveryEngineUploadEndpoint != "":
			attachments = cfg.DiscoveryEngineUploadEndpoint
		case app.Gem.EnterpriseUploadReadiness() != "":
			attachments = app.Gem.EnterpriseUploadReadiness()
		}
		fmt.Printf("  Attachments: %s\n", attachments)
		if widgetAuth := app.Gem.EnterpriseWidgetAuthStatus(); widgetAuth != "" {
			fmt.Printf("  Widget auth: %s\n", widgetAuth)
		} else {
			fmt.Printf("  Widget auth: cookie fallback (no csesidx yet — open the Gemini Enterprise tab once or set discovery_engine_csesidx)\n")
		}
	}
	fmt.Println()

	srv := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      0,
	}

	stopCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server failed: %v", err)
		}
	}()

	<-stopCtx.Done()
	log.Println("Shutting down server gracefully...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("Server forced shutdown: %v", err)
	}

	log.Println("Stopped.")
}
