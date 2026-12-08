package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	mailv1 "github.com/eleven-am/talos/api/mail/v1"
	"github.com/eleven-am/talos/internal/mail/cloudflare"
	"github.com/eleven-am/talos/internal/mail/controller"
	"github.com/eleven-am/talos/internal/mail/provisioner"
	"github.com/eleven-am/talos/internal/mail/usesend"
)

type options struct {
	enableMail     bool
	useSendURL     string
	probeAddress   string
	metricsAddress string
}

func main() {
	var opts options
	flag.BoolVar(&opts.enableMail, "enable-mail", true, "run the EmailSender operator")
	flag.StringVar(&opts.useSendURL, "usesend-url", usesend.DefaultURL, "useSend base URL, also written into app secrets")
	flag.StringVar(&opts.probeAddress, "health-probe-bind-address", ":8081", "health probe address")
	flag.StringVar(&opts.metricsAddress, "metrics-bind-address", "0", "metrics address, 0 disables")
	zapOptions := zap.Options{}
	zapOptions.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&zapOptions)))

	if err := run(opts); err != nil {
		ctrl.Log.Error(err, "manager stopped")
		os.Exit(1)
	}
}

func run(opts options) error {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return err
	}
	if err := mailv1.AddToScheme(scheme); err != nil {
		return err
	}
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: opts.metricsAddress},
		HealthProbeBindAddress: opts.probeAddress,
	})
	if err != nil {
		return err
	}
	if opts.enableMail {
		if err := setupMail(mgr, opts.useSendURL); err != nil {
			return fmt.Errorf("mail operator: %w", err)
		}
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return err
	}
	return mgr.Start(ctrl.SetupSignalHandler())
}

func setupMail(mgr ctrl.Manager, useSendURL string) error {
	adminKey, err := requiredEnv("USESEND_ADMIN_API_KEY")
	if err != nil {
		return err
	}
	cloudflareToken, err := requiredEnv("CLOUDFLARE_API_TOKEN")
	if err != nil {
		return err
	}
	domains := provisioner.New(usesend.NewClient(useSendURL, adminKey), cloudflare.NewClient(cloudflareToken))
	return (&controller.EmailSenderReconciler{
		Client:         mgr.GetClient(),
		Domains:        domains,
		UseSendURL:     useSendURL,
		PendingRequeue: time.Minute,
		ReadyRequeue:   10 * time.Minute,
	}).SetupWithManager(mgr)
}

func requiredEnv(name string) (string, error) {
	value := os.Getenv(name)
	if value == "" {
		return "", fmt.Errorf("environment variable %s is required", name)
	}
	return value, nil
}
