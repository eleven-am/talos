package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	infisical "github.com/infisical/go-sdk"

	"github.com/eleven-am/talos/internal/mail/cloudflare"
	"github.com/eleven-am/talos/internal/mail/dnsplan"
	"github.com/eleven-am/talos/internal/mail/provisioner"
	"github.com/eleven-am/talos/internal/mail/usesend"
)

const (
	infisicalSiteURL           = "https://eu.infisical.com"
	infisicalClientID          = "4e81b5dd-3333-4638-a3f5-2596e6bee75e"
	infisicalProjectID         = "d9444d7d-7787-4a83-898a-406224057ba8"
	infisicalEnvironment       = "prod"
	infisicalSecretKeychainEnt = "infisical-client-secret"
	verifyPoll                 = 30 * time.Second
	verifyTimeout              = time.Hour
)

type secretRef struct{ path, key string }

var errNotVerified = errors.New("domain is not verified")

var (
	useSendKeyRef      = secretRef{"/claude/usesend", "API_KEY"}
	cloudflareTokenRef = secretRef{"/cloudflare/api-token", "API_TOKEN"}
)

func main() {
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: usesend-domain add|remove <domain>")
	}
	flag.Parse()
	if flag.NArg() != 2 || (flag.Arg(0) != "add" && flag.Arg(0) != "remove") {
		flag.Usage()
		os.Exit(1)
	}
	err := run(context.Background(), flag.Arg(0), flag.Arg(1))
	switch {
	case errors.Is(err, errNotVerified):
		os.Exit(2)
	case err != nil:
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, action, domain string) error {
	domains, err := connect(ctx)
	if err != nil {
		return err
	}
	if action == "remove" {
		return remove(ctx, domains, domain)
	}
	return add(ctx, domains, domain)
}

func add(ctx context.Context, domains *provisioner.Provisioner, name string) error {
	ensured, err := domains.Ensure(ctx, name)
	if err != nil {
		return err
	}
	fmt.Printf("useSend domain %s id=%d status=%s\n", name, ensured.Domain.ID, ensured.Domain.Status)
	printRecords("keep   ", ensured.Kept)
	printRecords("created", ensured.Created)
	result, err := domains.VerifyAndWait(ctx, ensured.Domain.ID, verifyPoll, verifyTimeout)
	if err != nil {
		return err
	}
	switch result {
	case provisioner.Verified:
		fmt.Println("verified")
		return nil
	case provisioner.VerificationFailed:
		fmt.Println("verification FAILED: compare the DNS records with the domain page in useSend")
	default:
		fmt.Println("still pending after 1 hour: check the domain page in useSend")
	}
	return errNotVerified
}

func remove(ctx context.Context, domains *provisioner.Provisioner, name string) error {
	removed, err := domains.Remove(ctx, name)
	if err != nil {
		return err
	}
	if !removed.Found {
		fmt.Printf("useSend has no domain %s; nothing removed\n", name)
		return nil
	}
	printRecords("deleted", removed.Deleted)
	fmt.Printf("deleted useSend domain %s id=%d\n", name, removed.Domain.ID)
	return nil
}

func printRecords(verb string, records []dnsplan.Record) {
	for _, record := range records {
		fmt.Printf("%s %-3s %s\n", verb, record.Type, record.Name)
	}
}

func connect(ctx context.Context) (*provisioner.Provisioner, error) {
	clientSecret, err := keychainSecret(infisicalSecretKeychainEnt)
	if err != nil {
		return nil, err
	}
	noRefresh := false
	client := infisical.NewInfisicalClient(ctx, infisical.Config{SiteUrl: infisicalSiteURL, AutoTokenRefresh: &noRefresh, SilentMode: true})
	if _, err := client.Auth().UniversalAuthLogin(infisicalClientID, clientSecret); err != nil {
		return nil, fmt.Errorf("infisical login: %w", err)
	}
	useSendKey, err := fetchSecret(client, useSendKeyRef)
	if err != nil {
		return nil, err
	}
	cloudflareToken, err := fetchSecret(client, cloudflareTokenRef)
	if err != nil {
		return nil, err
	}
	return provisioner.New(usesend.NewClient(usesend.DefaultURL, useSendKey), cloudflare.NewClient(cloudflareToken)), nil
}

func fetchSecret(client infisical.InfisicalClientInterface, ref secretRef) (string, error) {
	secret, err := client.Secrets().Retrieve(infisical.RetrieveSecretOptions{
		SecretKey: ref.key, ProjectID: infisicalProjectID, Environment: infisicalEnvironment, SecretPath: ref.path,
	})
	if err != nil {
		return "", fmt.Errorf("read %s/%s from Infisical: %w", ref.path, ref.key, err)
	}
	return secret.SecretValue, nil
}

func keychainSecret(service string) (string, error) {
	out, err := exec.Command("security", "find-generic-password", "-s", service, "-w").Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", fmt.Errorf("could not read %s from the macOS keychain", service)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
