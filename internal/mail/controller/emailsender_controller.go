package controller

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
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

var errSecretNotOwned = errors.New("a secret with this name already exists and is not managed by this EmailSender")

type DomainProvisioner interface {
	Ensure(ctx context.Context, name string) (provisioner.Ensured, error)
	RequestVerification(ctx context.Context, id int) error
	Remove(ctx context.Context, name string) (provisioner.Removed, error)
}

type EmailSenderReconciler struct {
	Client         client.Client
	Domains        DomainProvisioner
	UseSendURL     string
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
		Owns(&corev1.Secret{}).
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
	var apiKey string
	if sender.WantsAppSecret() {
		key, err := r.apiKey(ctx, sender)
		if err != nil {
			return r.blocked("MissingAPIKey", err), nil
		}
		apiKey = key
	}

	ensured, err := r.Domains.Ensure(ctx, sender.Spec.Domain)
	var conflict *dnsplan.ConflictError
	if errors.As(err, &conflict) {
		return r.blocked("DNSConflict", conflict), nil
	}
	if err != nil {
		return outcome{}, fmt.Errorf("ensure domain %s: %w", sender.Spec.Domain, err)
	}

	if ensured.Domain.Status != usesend.StatusSuccess {
		if err := r.Domains.RequestVerification(ctx, ensured.Domain.ID); err != nil {
			return outcome{}, fmt.Errorf("request verification of %s: %w", sender.Spec.Domain, err)
		}
		return r.awaitingVerification(ensured), nil
	}

	if !sender.WantsAppSecret() {
		if err := r.deleteManagedSecret(ctx, sender); err != nil {
			return outcome{}, fmt.Errorf("delete secret %s: %w", sender.SecretName(), err)
		}
		return r.domainReady(), nil
	}

	err = r.writeSecret(ctx, sender, apiKey)
	if errors.Is(err, errSecretNotOwned) {
		return r.verifiedButBlocked("SecretConflict", err), nil
	}
	if err != nil {
		return outcome{}, fmt.Errorf("write secret %s: %w", sender.SecretName(), err)
	}
	return r.ready(sender), nil
}

func (r *EmailSenderReconciler) apiKey(ctx context.Context, sender *mailv1.EmailSender) (string, error) {
	var secret corev1.Secret
	key := types.NamespacedName{Namespace: sender.Namespace, Name: sender.Spec.APIKeySecretRef.Name}
	if err := r.Client.Get(ctx, key, &secret); err != nil {
		return "", fmt.Errorf("read secret %s: %w", key.Name, err)
	}
	value := secret.Data[sender.APIKeyField()]
	if len(value) == 0 {
		return "", fmt.Errorf("secret %s has no %s", key.Name, sender.APIKeyField())
	}
	return string(value), nil
}

func (r *EmailSenderReconciler) writeSecret(ctx context.Context, sender *mailv1.EmailSender, apiKey string) error {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: sender.SecretName(), Namespace: sender.Namespace}}
	_, err := controllerutil.CreateOrUpdate(ctx, r.Client, secret, func() error {
		if secret.ResourceVersion != "" && !metav1.IsControlledBy(secret, sender) {
			return errSecretNotOwned
		}
		secret.Type = corev1.SecretTypeOpaque
		secret.Data = map[string][]byte{
			"USESEND_URL":     []byte(r.UseSendURL),
			"USESEND_API_KEY": []byte(apiKey),
			"EMAIL_FROM":      []byte(sender.Spec.From),
			"EMAIL_DOMAIN":    []byte(sender.Spec.Domain),
		}
		return controllerutil.SetControllerReference(sender, secret, r.Client.Scheme())
	})
	return err
}

func (r *EmailSenderReconciler) deleteManagedSecret(ctx context.Context, sender *mailv1.EmailSender) error {
	var secret corev1.Secret
	key := types.NamespacedName{Namespace: sender.Namespace, Name: sender.SecretName()}
	if err := r.Client.Get(ctx, key, &secret); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(&secret, sender) {
		return nil
	}
	return client.IgnoreNotFound(r.Client.Delete(ctx, &secret))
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

func (r *EmailSenderReconciler) ready(sender *mailv1.EmailSender) outcome {
	return outcome{
		verified: condition(mailv1.ConditionDomainVerified, metav1.ConditionTrue, "Verified", "useSend verified the domain"),
		ready:    condition(mailv1.ConditionReady, metav1.ConditionTrue, "Ready", "secret "+sender.SecretName()+" is ready"),
		requeue:  r.ReadyRequeue,
	}
}

func (r *EmailSenderReconciler) domainReady() outcome {
	return outcome{
		verified: condition(mailv1.ConditionDomainVerified, metav1.ConditionTrue, "Verified", "useSend verified the domain"),
		ready:    condition(mailv1.ConditionReady, metav1.ConditionTrue, "DomainReady", "domain verified; no app secret requested"),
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
		ready:    condition(mailv1.ConditionReady, metav1.ConditionFalse, "AwaitingVerification", "the secret is written once the domain is verified"),
		requeue:  r.PendingRequeue,
	}
}

func (r *EmailSenderReconciler) blocked(reason string, cause error) outcome {
	return outcome{
		verified: condition(mailv1.ConditionDomainVerified, metav1.ConditionUnknown, reason, cause.Error()),
		ready:    condition(mailv1.ConditionReady, metav1.ConditionFalse, reason, cause.Error()),
		requeue:  r.PendingRequeue,
	}
}

func (r *EmailSenderReconciler) verifiedButBlocked(reason string, cause error) outcome {
	return outcome{
		verified: condition(mailv1.ConditionDomainVerified, metav1.ConditionTrue, "Verified", "useSend verified the domain"),
		ready:    condition(mailv1.ConditionReady, metav1.ConditionFalse, reason, cause.Error()),
		requeue:  r.PendingRequeue,
	}
}

func condition(conditionType string, status metav1.ConditionStatus, reason, message string) metav1.Condition {
	return metav1.Condition{Type: conditionType, Status: status, Reason: reason, Message: message}
}
