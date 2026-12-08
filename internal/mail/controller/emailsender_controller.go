package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	mailv1 "github.com/eleven-am/talos/api/mail/v1"
	"github.com/eleven-am/talos/internal/mail/dnsplan"
	"github.com/eleven-am/talos/internal/mail/provisioner"
	"github.com/eleven-am/talos/internal/mail/usesend"
)

const finalizer = "mail.maix.ovh/domain-cleanup"

type DomainProvisioner interface {
	Ensure(ctx context.Context, name string) (provisioner.Ensured, error)
	RequestVerification(ctx context.Context, id int) error
	Remove(ctx context.Context, name string) (provisioner.Removed, error)
}

type EmailSenderReconciler struct {
	Client         client.Client
	Domains        DomainProvisioner
	PendingRequeue time.Duration
	ReadyRequeue   time.Duration
}

type outcome struct {
	verified metav1.Condition
	ready    metav1.Condition
	requeue  time.Duration
}

func (r *EmailSenderReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&mailv1.EmailSender{}).
		Named("emailsender").
		Complete(r)
}

func (r *EmailSenderReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var sender mailv1.EmailSender
	if err := r.Client.Get(ctx, req.NamespacedName, &sender); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !sender.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.finalize(ctx, &sender)
	}
	if controllerutil.AddFinalizer(&sender, finalizer) {
		if err := r.Client.Update(ctx, &sender); err != nil {
			return ctrl.Result{}, err
		}
	}
	result, err := r.provision(ctx, &sender)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.writeStatus(ctx, &sender, result); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: result.requeue}, nil
}

func (r *EmailSenderReconciler) provision(ctx context.Context, sender *mailv1.EmailSender) (outcome, error) {
	ensured, err := r.Domains.Ensure(ctx, sender.Spec.Domain)
	var conflict *dnsplan.ConflictError
	if errors.As(err, &conflict) {
		return r.dnsConflict(conflict), nil
	}
	if err != nil {
		return outcome{}, fmt.Errorf("ensure domain %s: %w", sender.Spec.Domain, err)
	}

	if ensured.Domain.Status == usesend.StatusSuccess {
		return r.ready(), nil
	}
	if err := r.Domains.RequestVerification(ctx, ensured.Domain.ID); err != nil {
		return outcome{}, fmt.Errorf("request verification of %s: %w", sender.Spec.Domain, err)
	}
	return r.awaitingVerification(ensured), nil
}

func (r *EmailSenderReconciler) finalize(ctx context.Context, sender *mailv1.EmailSender) error {
	if !controllerutil.ContainsFinalizer(sender, finalizer) {
		return nil
	}
	if sender.Spec.DeletionPolicy == mailv1.DeletionPolicyDelete {
		shared, err := r.domainUsedElsewhere(ctx, sender)
		if err != nil {
			return err
		}
		if !shared {
			removed, err := r.Domains.Remove(ctx, sender.Spec.Domain)
			if err != nil {
				return err
			}
			log.FromContext(ctx).Info("removed useSend domain", "domain", sender.Spec.Domain, "found", removed.Found, "dnsDeleted", len(removed.Deleted))
		}
	}
	controllerutil.RemoveFinalizer(sender, finalizer)
	return r.Client.Update(ctx, sender)
}

func (r *EmailSenderReconciler) domainUsedElsewhere(ctx context.Context, sender *mailv1.EmailSender) (bool, error) {
	var all mailv1.EmailSenderList
	if err := r.Client.List(ctx, &all); err != nil {
		return false, err
	}
	for _, other := range all.Items {
		if other.DeletionTimestamp.IsZero() && other.Spec.Domain == sender.Spec.Domain {
			return true, nil
		}
	}
	return false, nil
}

func (r *EmailSenderReconciler) writeStatus(ctx context.Context, sender *mailv1.EmailSender, result outcome) error {
	sender.Status.ObservedGeneration = sender.Generation
	for _, c := range []metav1.Condition{result.verified, result.ready} {
		c.ObservedGeneration = sender.Generation
		meta.SetStatusCondition(&sender.Status.Conditions, c)
	}
	err := r.Client.Status().Update(ctx, sender)
	if apierrors.IsConflict(err) {
		return nil
	}
	return err
}

func (r *EmailSenderReconciler) ready() outcome {
	return outcome{
		verified: condition(mailv1.ConditionDomainVerified, metav1.ConditionTrue, "Verified", "useSend verified the domain"),
		ready:    condition(mailv1.ConditionReady, metav1.ConditionTrue, "Ready", "the domain is registered, published and verified"),
		requeue:  r.ReadyRequeue,
	}
}

func (r *EmailSenderReconciler) awaitingVerification(ensured provisioner.Ensured) outcome {
	reason := "Pending"
	if ensured.Domain.Status == usesend.StatusFailed {
		reason = "Failed"
	}
	message := fmt.Sprintf("useSend status %s, verification requested; DNS records created %d, kept %d",
		ensured.Domain.Status, len(ensured.Created), len(ensured.Kept))
	return outcome{
		verified: condition(mailv1.ConditionDomainVerified, metav1.ConditionFalse, reason, message),
		ready:    condition(mailv1.ConditionReady, metav1.ConditionFalse, "AwaitingVerification", "waiting for useSend to verify the domain"),
		requeue:  r.PendingRequeue,
	}
}

func (r *EmailSenderReconciler) dnsConflict(cause *dnsplan.ConflictError) outcome {
	return outcome{
		verified: condition(mailv1.ConditionDomainVerified, metav1.ConditionUnknown, "DNSConflict", cause.Error()),
		ready:    condition(mailv1.ConditionReady, metav1.ConditionFalse, "DNSConflict", cause.Error()),
		requeue:  r.PendingRequeue,
	}
}

func condition(conditionType string, status metav1.ConditionStatus, reason, message string) metav1.Condition {
	return metav1.Condition{Type: conditionType, Status: status, Reason: reason, Message: message}
}
