package controller

import (
	"context"
	"errors"
	"testing"
	"time"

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
		Spec:       mailv1.EmailSenderSpec{Domain: domain, DeletionPolicy: policy},
	}
}

func setup(t *testing.T, domains *fakeDomains, objects ...client.Object) (*EmailSenderReconciler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := mailv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&mailv1.EmailSender{}).WithObjects(objects...).Build()
	return &EmailSenderReconciler{Client: c, Domains: domains, PendingRequeue: pending, ReadyRequeue: ready}, c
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

func TestVerifiedDomainIsReady(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusSuccess}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""))

	result := reconcile(t, r, "hermes")

	s := fetch(t, c, "hermes")
	requireCondition(t, s, mailv1.ConditionReady, metav1.ConditionTrue, "Ready")
	requireCondition(t, s, mailv1.ConditionDomainVerified, metav1.ConditionTrue, "Verified")
	if result.RequeueAfter != ready || domains.verifyCalls != 0 || s.Status.ObservedGeneration != s.Generation {
		t.Fatalf("requeue=%v verifyCalls=%d status=%+v", result.RequeueAfter, domains.verifyCalls, s.Status)
	}
}

func TestUnverifiedDomainRequestsVerification(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusNotStarted}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""))

	result := reconcile(t, r, "hermes")

	s := fetch(t, c, "hermes")
	requireCondition(t, s, mailv1.ConditionReady, metav1.ConditionFalse, "AwaitingVerification")
	requireCondition(t, s, mailv1.ConditionDomainVerified, metav1.ConditionFalse, "Pending")
	if domains.verifyCalls != 1 || result.RequeueAfter != pending {
		t.Fatalf("verifyCalls=%d requeue=%v", domains.verifyCalls, result.RequeueAfter)
	}
}

func TestPendingDomainRequestsVerificationOnEveryPass(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusPending}
	r, _ := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""))
	reconcile(t, r, "hermes")
	reconcile(t, r, "hermes")
	if domains.verifyCalls != 2 {
		t.Fatalf("verifyCalls = %d, want 2", domains.verifyCalls)
	}
}

func TestFailedDomainIsReportedAsFailedAndReVerified(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusFailed}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""))
	reconcile(t, r, "hermes")
	requireCondition(t, fetch(t, c, "hermes"), mailv1.ConditionDomainVerified, metav1.ConditionFalse, "Failed")
	if domains.verifyCalls != 1 {
		t.Fatalf("verifyCalls = %d", domains.verifyCalls)
	}
}

func TestDNSConflictIsReportedWithoutRetryStorm(t *testing.T) {
	conflict := &dnsplan.ConflictError{Wanted: dnsplan.Record{Type: "MX", Name: "mail.hermes.maix.ovh"}, Found: dnsplan.Record{Content: "inbound.example.net"}}
	r, c := setup(t, &fakeDomains{ensureErr: conflict}, sender("hermes", "hermes.maix.ovh", ""))

	result := reconcile(t, r, "hermes")

	requireCondition(t, fetch(t, c, "hermes"), mailv1.ConditionReady, metav1.ConditionFalse, "DNSConflict")
	if result.RequeueAfter != pending {
		t.Fatalf("requeue = %v", result.RequeueAfter)
	}
}

func TestTransientUseSendErrorKeepsTheLastKnownStatus(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusSuccess}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", ""))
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
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", mailv1.DeletionPolicyRetain))
	deleteAndReconcile(t, r, c, "hermes")
	if len(domains.removedNames) != 0 {
		t.Fatalf("removed %v", domains.removedNames)
	}
}

func TestDeleteWithDeletePolicyRemovesAnUnsharedDomain(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusSuccess}
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", mailv1.DeletionPolicyDelete))
	deleteAndReconcile(t, r, c, "hermes")
	if len(domains.removedNames) != 1 || domains.removedNames[0] != "hermes.maix.ovh" {
		t.Fatalf("removed %v", domains.removedNames)
	}
}

func TestDeleteWithDeletePolicyKeepsADomainAnotherSenderUses(t *testing.T) {
	domains := &fakeDomains{status: usesend.StatusSuccess}
	other := sender("digest", "hermes.maix.ovh", mailv1.DeletionPolicyRetain)
	r, c := setup(t, domains, sender("hermes", "hermes.maix.ovh", mailv1.DeletionPolicyDelete), other)
	deleteAndReconcile(t, r, c, "hermes")
	if len(domains.removedNames) != 0 {
		t.Fatalf("removed %v", domains.removedNames)
	}
}
