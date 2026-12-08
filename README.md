# talos

Kubernetes operators for the Talos homelab cluster. One manager binary runs every operator; each is switched on with a flag.

| Operator | API | Flag |
| --- | --- | --- |
| EmailSender | `mail.maix.ovh/v1` | `--enable-mail` (default on) |

## EmailSender

Gives an app a verified sending domain in useSend and a ready-to-use Secret.

1. In the useSend dashboard, create an API key limited to the app's domain and store it in Infisical.
2. Sync it into the app's namespace (an `InfisicalStaticSecret`), then declare:

```yaml
apiVersion: mail.maix.ovh/v1
kind: EmailSender
metadata:
  name: hermes
  namespace: hermes
spec:
  domain: hermes.maix.ovh
  from: "Hermes <noreply@hermes.maix.ovh>"
  apiKeySecretRef:
    name: hermes-usesend   # key defaults to API_KEY
  deletionPolicy: Retain    # or Delete
```

The operator registers the domain in useSend, publishes its MX/TXT records in Cloudflare (never overwriting a different record, keeping any existing DMARC), requests verification every minute until useSend reports it verified, then writes Secret `hermes-email` with `USESEND_URL`, `USESEND_API_KEY`, `EMAIL_FROM` and `EMAIL_DOMAIN`.

```
kubectl get es -A
NAME     DOMAIN            VERIFIED   READY
hermes   hermes.maix.ovh   True       True
```

`apiKeySecretRef` is optional. Without it the operator only manages the domain (registered, DNS published, verified; Ready reason `DomainReady`) and writes no Secret, which suits apps that already hold their own key. Removing the reference later deletes the Secret the operator had written.

Deleting the EmailSender deletes its Secret. With `deletionPolicy: Delete` it also removes the useSend domain and its DNS records, unless another EmailSender uses the same domain. `spec.domain` cannot be changed; create a new EmailSender instead.

## usesend-domain CLI

The same provisioning logic for one-off use from a Mac (reads secrets from Infisical via the `infisical-client-secret` keychain entry):

```
go install ./cmd/usesend-domain
usesend-domain add app.maix.ovh      # exit 0 verified, 2 not verified, 1 error
usesend-domain remove app.maix.ovh
```

## Development

```
go test ./...
go tool controller-gen object paths=./api/... crd:crdVersions=v1 output:crd:dir=config/crd paths=./api/...
docker buildx build --platform linux/amd64 -t zot.maix.ovh/talos-operator:<version> --load .
```

`config/` is the kustomize base (CRDs, RBAC, Deployment). The cluster pulls it through a Flux `GitRepository` pinned to a tag, from `eleven-am/homelab` `clusters/talos-cluster/talos-operator/`, which also owns the `talos-system` namespace and the `talos-operator-secrets` Secret (`USESEND_ADMIN_API_KEY`, `CLOUDFLARE_API_TOKEN`).
