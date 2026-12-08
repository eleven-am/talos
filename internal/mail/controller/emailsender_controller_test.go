package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	mailv1 "github.com/eleven-am/talos/api/mail/v1"
	"github.com/eleven-am/talos/internal/mail/dnsplan"
	"github.com/eleven-am/talos/internal/mail/provisioner"
	"github.com/eleven-am/talos/internal/mail/usesend"
)

const (
	namespace = "hermes"
	pending   = time.Minute
	ready     = 10 * time.Minute
)

type fakeDomains struct {
	status       usesend.Status
	ensureErr    error
	ensured      []string
	verifyCalls  int
	removedNames []string
}

func (f *fakeDomains) Ensure(_ context.Context, name string) (provisioner.Ensured, error) {
	f.ensured = append(f.ensured, name)
	if f.ensureErr != nil {
		return provisioner.Ensured{}, f.ensureErr
	}
	return provisioner.Ensured{Domain: usesend.Domain{ID: 7, Name: name, Status: f.status}}, nil
}

func (f *fakeDomains) RequestVerification(context.Context, int) error {
	f.verifyCalls++
	return nil
}

func (f *fakeDomains) Remove(_ context.Context, name string) (provisioner.Removed, error) {
	f.removedNames = append(f.removedNames, name)
	return provisioner.Removed{Found: true}, nil
}

func sender(name, domain string, policy mailv1.DeletionPolicy) *mailv1.EmailSender {
	return &mailv1.EmailSender{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, UID: types.UID(name + "-uid")},
		Spec: mailv1.EmailSenderSpec{
			Domain:          domain,
			From:            "Hermes <noreply@" + domain + ">",
			APIKeySecretRef: &mailv1.SecretKeyRef{Name: "hermes-usesend", Key: "API_KEY"},
			DeletionPolicy:  policy,
		},
	}
}

func apiKeySecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "hermes-usesend", Namespace: namespace},
		Data:       map[string][]byte{"API_KEY": []byte("us_test_key")},
	}
}

func setup(t *testing.T, domains *fakeDomains, objects ...client.Object) (*EmailSenderReconciler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := mailv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&mailv1.EmailSender{}).WithObjects(objects...).Build()
	return &EmailSenderReconciler{
		Client: c, Domains: domains, UseSendURL: "https://usesend.example",
		PendingRequeue: pending, ReadyRequeue: ready,
	}, c
}

func reconcile(t *testing.T, r *EmailSenderReconciler, name string) ctrl.Result {
	t.Helper()
	result, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: namespace, Name: name}})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return result
}

func fetch(t *testing.T, c client.Client, name string) *mailv1.EmailSender {
	t.Helper()
	var s mailv1.EmailSender
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: name}, &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

func requireCondition(t *testing.T, s *mailv1.EmailSender, conditionType string, status metav1.ConditionStatus, reason string) {
	t.Helper()
	got := meta.FindStatusCondition(s.Status.Conditions, conditionType)
	if got == nil || got.Status != status || got.Reason != reason {
		t.Fatalf("%s = %+v, want %s/%s", conditionType, got, status, reason)
	}
}

func TestVerifiedDomainWritesTheAppSecret(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusSuccess}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""), apiKeySecret())

	result := reconcile(t, r, "hermes")

	var secret corev1.Secret
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: "hermes-email"}, &secret); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"USESEND_URL": "https://usesend.example", "USESEND_API_KEY": "us_test_key",
		"EMAIL_FROM": "Hermes <noreply@hermes.maix.ovh>", "EMAIL_DOMAIN": "hermes.maix.ovh",
	}
	for key, value := range want {
		if string(secret.Data[key]) != value {
			t.Fatalf("secret %s = %q, want %q", key, secret.Data[key], value)
		}
	}
	if len(secret.OwnerReferences) != 1 || secret.OwnerReferences[0].Name != "hermes" {
		t.Fatalf("owner references = %+v", secret.OwnerReferences)
	}
	s := fetch(t, c, "hermes")
	requireCondition(t, s, mailv1.ConditionReady, metav1.ConditionTrue, "Ready")
	requireCondition(t, s, mailv1.ConditionDomainVerified, metav1.ConditionTrue, "Verified")
	if result.RequeueAfter != ready || domains.verifyCalls != 0 {
		t.Fatalf("requeue=%v verifyCalls=%d", result.RequeueAfter, domains.verifyCalls)
	}
}

func TestUnverifiedDomainRequestsVerificationAndWritesNoSecret(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusNotStarted}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""), apiKeySecret())

	result := reconcile(t, r, "hermes")

	var secret corev1.Secret
	err := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: "hermes-email"}, &secret)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("secret lookup err = %v", err)
	}
	s := fetch(t, c, "hermes")
	requireCondition(t, s, mailv1.ConditionReady, metav1.ConditionFalse, "AwaitingVerification")
	requireCondition(t, s, mailv1.ConditionDomainVerified, metav1.ConditionFalse, "Pending")
	if domains.verifyCalls != 1 || result.RequeueAfter != pending {
		t.Fatalf("verifyCalls=%d requeue=%v", domains.verifyCalls, result.RequeueAfter)
	}
}

func TestPendingDomainRequestsVerificationOnEveryPass(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusPending}
	r, _ := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""), apiKeySecret())
	reconcile(t, r, "hermes")
	reconcile(t, r, "hermes")
	if domains.verifyCalls != 2 {
		t.Fatalf("verifyCalls = %d, want 2", domains.verifyCalls)
	}
}

func TestMissingAPIKeySecretStopsBeforeTouchingUseSend(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusSuccess}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""))

	reconcile(t, r, "hermes")

	requireCondition(t, fetch(t, c, "hermes"), mailv1.ConditionReady, metav1.ConditionFalse, "MissingAPIKey")
	if len(domains.ensured) != 0 {
		t.Fatalf("ensure called for %v", domains.ensured)
	}
}

func TestDNSConflictIsReportedWithoutRetryStorm(t *testing.T) {
	conflict := &dnsplan.ConflictError{Wanted: dnsplan.Record{Type: "MX", Name: "mail.hermes.maix.ovh"}, Found: dnsplan.Record{Content: "inbound.example.net"}}
	domains := &fakeDomains{ensureErr: conflict}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""), apiKeySecret())

	result := reconcile(t, r, "hermes")

	requireCondition(t, fetch(t, c, "hermes"), mailv1.ConditionReady, metav1.ConditionFalse, "DNSConflict")
	if result.RequeueAfter != pending {
		t.Fatalf("requeue = %v", result.RequeueAfter)
	}
}

func deleteAndReconcile(t *testing.T, r *EmailSenderReconciler, c client.Client, name string) {
	t.Helper()
	reconcile(t, r, name)
	if err := c.Delete(context.Background(), fetch(t, c, name)); err != nil {
		t.Fatal(err)
	}
	reconcile(t, r, name)
	var gone mailv1.EmailSender
	err := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: name}, &gone)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expected %s to be gone after finalizer removal, err = %v", name, err)
	}
}

func TestDeleteWithRetainKeepsTheDomain(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusSuccess}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", mailv1.DeletionPolicyRetain), apiKeySecret())
	deleteAndReconcile(t, r, c, "hermes")
	if len(domains.removedNames) != 0 {
		t.Fatalf("removed %v", domains.removedNames)
	}
}

func TestDeleteWithDeletePolicyRemovesAnUnsharedDomain(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusSuccess}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", mailv1.DeletionPolicyDelete), apiKeySecret())
	deleteAndReconcile(t, r, c, "hermes")
	if len(domains.removedNames) != 1 || domains.removedNames[0] != "hermes.maix.ovh" {
		t.Fatalf("removed %v", domains.removedNames)
	}
}

func TestDeleteWithDeletePolicyKeepsADomainAnotherSenderUses(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusSuccess}
	other := sender("digest", "hermes.maix.ovh", mailv1.DeletionPolicyRetain)
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", mailv1.DeletionPolicyDelete), other, apiKeySecret())
	deleteAndReconcile(t, r, c, "hermes")
	if len(domains.removedNames) != 0 {
		t.Fatalf("removed %v", domains.removedNames)
	}
}

func TestFailedDomainIsReportedAsFailedAndReVerified(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusFailed}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""), apiKeySecret())
	reconcile(t, r, "hermes")
	requireCondition(t, fetch(t, c, "hermes"), mailv1.ConditionDomainVerified, metav1.ConditionFalse, "Failed")
	if domains.verifyCalls != 1 {
		t.Fatalf("verifyCalls = %d", domains.verifyCalls)
	}
}

func TestTransientUseSendErrorKeepsTheLastKnownStatus(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusSuccess}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""), apiKeySecret())
	reconcile(t, r, "hermes")

	domains.ensureErr = errors.New("useSend unreachable")
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: namespace, Name: "hermes"}})
	if err == nil {
		t.Fatal("expected the transient error to be returned for backoff")
	}
	s := fetch(t, c, "hermes")
	requireCondition(t, s, mailv1.ConditionReady, metav1.ConditionTrue, "Ready")
	requireCondition(t, s, mailv1.ConditionDomainVerified, metav1.ConditionTrue, "Verified")
}

func TestExistingUnmanagedSecretIsNotTakenOver(t *testing.T) {
	foreign := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "hermes-email", Namespace: namespace},
		Data:       map[string][]byte{"MINE": []byte("keep me")},
	}
	domains := &fakeDomains{status: usesend.StatusSuccess}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""), apiKeySecret(), foreign)

	reconcile(t, r, "hermes")

	s := fetch(t, c, "hermes")
	requireCondition(t, s, mailv1.ConditionReady, metav1.ConditionFalse, "SecretConflict")
	requireCondition(t, s, mailv1.ConditionDomainVerified, metav1.ConditionTrue, "Verified")
	var secret corev1.Secret
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: "hermes-email"}, &secret); err != nil {
		t.Fatal(err)
	}
	if string(secret.Data["MINE"]) != "keep me" || len(secret.OwnerReferences) != 0 {
		t.Fatalf("foreign secret was modified: %+v", secret)
	}
}

func domainOnly(name, domain string) *mailv1.EmailSender {
	s := sender(name, domain, mailv1.DeletionPolicyRetain)
	s.Spec.APIKeySecretRef = nil
	return s
}

func TestDomainOnlySenderBecomesReadyWithoutAnAppSecret(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusSuccess}
	r, c := setup(t, domains, domainOnly("forseti", "forseti.maix.ovh"))

	result := reconcile(t, r, "forseti")

	s := fetch(t, c, "forseti")
	requireCondition(t, s, mailv1.ConditionReady, metav1.ConditionTrue, "DomainReady")
	requireCondition(t, s, mailv1.ConditionDomainVerified, metav1.ConditionTrue, "Verified")
	var secret corev1.Secret
	err := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: "forseti-email"}, &secret)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("secret lookup err = %v", err)
	}
	if len(domains.ensured) != 1 || result.RequeueAfter != ready {
		t.Fatalf("ensured=%v requeue=%v", domains.ensured, result.RequeueAfter)
	}
}

func TestRemovingTheKeyReferenceDeletesTheAppSecret(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusSuccess}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""), apiKeySecret())
	reconcile(t, r, "hermes")

	s := fetch(t, c, "hermes")
	s.Spec.APIKeySecretRef = nil
	if err := c.Update(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	reconcile(t, r, "hermes")

	var secret corev1.Secret
	err := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: "hermes-email"}, &secret)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expected hermes-email to be deleted, err = %v", err)
	}
	requireCondition(t, fetch(t, c, "hermes"), mailv1.ConditionReady, metav1.ConditionTrue, "DomainReady")
}

func TestDomainOnlySenderLeavesAnUnmanagedSecretAlone(t *testing.T) {
	foreign := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "forseti-email", Namespace: namespace},
		Data:       map[string][]byte{"MINE": []byte("keep me")},
	}
	r, c := setup(t, &fakeDomains{status: usesend.StatusSuccess}, domainOnly("forseti", "forseti.maix.ovh"), foreign)
	reconcile(t, r, "forseti")
	var secret corev1.Secret
	if err := c.Get(context.Background(), types.NamespacedName{Namespace: namespace, Name: "forseti-email"}, &secret); err != nil {
		t.Fatalf("unmanaged secret was deleted: %v", err)
	}
}
