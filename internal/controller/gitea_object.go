package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	hyperv1 "hyperspike.io/forge-operator/api/v1"
	hclient "hyperspike.io/forge-operator/internal/client"
)

const (
	credentialsAccessKey   = "accessKey"
	credentialsIRSA        = "irsa"
	credentialsPodIdentity = "podIdentity"

	// keyRotation is how often the access key Gitea uses is replaced.
	keyRotation = 7 * 24 * time.Hour
	// keyGrace is how long a replaced key keeps working, so the pod still
	// using it has rolled onto the new one before it goes.
	keyGrace = 24 * time.Hour
	// rotationRetry is how soon a failed rotation is tried again.
	rotationRetry = time.Hour

	// Annotations on Gitea's ServiceAccount. objectRoleAnnotation marks a
	// role the operator bound to it; objectRoleHashAnnotation records what
	// the role was ensured from, so unchanged roles cost no cloud calls.
	irsaRoleAnnotation       = "eks.amazonaws.com/role-arn"
	objectRoleAnnotation     = "hyperspike.io/object-role-arn"
	objectRoleHashAnnotation = "hyperspike.io/object-role-hash"

	// Keys of the <name>-object Secret. created is when access was made;
	// previous is the key it replaced, deleted keyGrace after rotated.
	objectAccessKey   = "access"
	objectSecretKey   = "secret"
	objectCreatedKey  = "created"
	objectPreviousKey = "previous"
	objectRotatedKey  = "rotated"
)

// objectAccess is how Gitea reaches its bucket.
type objectAccess struct {
	access, secret string
	// role is the IAM role Gitea's ServiceAccount assumes, without a key.
	role string
	// requeue is when the key next needs rotating, or its predecessor
	// deleting. Zero means never.
	requeue time.Duration
}

func objectCredentials(gitea *hyperv1.Forge) string {
	if c := gitea.Spec.ObjectStorage.Credentials; c != "" {
		return c
	}
	return credentialsAccessKey
}

func (r *ForgeReconciler) now() time.Time {
	if r.Clock != nil {
		return r.Clock.Now()
	}
	return time.Now()
}

func (r *ForgeReconciler) objectClient(ctx context.Context, opts *hclient.ObjectOpts) (hclient.ObjectClient, error) {
	if r.NewObjectClient != nil {
		return r.NewObjectClient(ctx, opts)
	}
	return hclient.NewObjectClient(ctx, opts)
}

// The operator reads the cluster's OIDC issuer for IRSA.
// +kubebuilder:rbac:urls=/.well-known/openid-configuration,verbs=get

func (r *ForgeReconciler) upsertObject(ctx context.Context, gitea *hyperv1.Forge) (objectAccess, error) {
	logger := log.FromContext(ctx)

	// Forgejo has no Azure Blob storage, and Azure no S3 API.
	if objectStorageType(gitea) == Azure && isForgejo(forgeImage(gitea)) {
		return objectAccess{}, errors.New("forgejo can't use object storage of type azure")
	}
	objClient, err := r.objectClient(ctx, objectStorageOpts(gitea))
	if err != nil {
		logger.Error(err, "failed to create object client")
		return objectAccess{}, err
	}
	buckets, err := objClient.ListBuckets()
	if err != nil {
		logger.Error(err, "failed to list buckets")
		return objectAccess{}, err
	}
	recordPrefix := gitea.Annotations[objectPrefixAnnotation] == ""
	if recordPrefix {
		// objectPrefix gives an unrecorded Gitea the legacy prefix when it
		// holds the finalizer. One without it may still have a bucket under
		// the legacy prefix, from a release before the rename that stopped
		// before adding the finalizer; it keeps that bucket, with a client
		// made for its prefix.
		prefix := objectPrefix(gitea)
		if prefix == hclient.NamePrefix {
			legacy := gitea.DeepCopy()
			setObjectPrefix(legacy, hclient.LegacyNamePrefix)
			if slices.Contains(buckets, objectBucketName(legacy)) {
				prefix = hclient.LegacyNamePrefix
				if objClient, err = r.objectClient(ctx, objectStorageOpts(legacy)); err != nil {
					logger.Error(err, "failed to create object client")
					return objectAccess{}, err
				}
			}
		}
		setObjectPrefix(gitea, prefix)
	}
	bucketName := objectBucketName(gitea)
	found := slices.Contains(buckets, bucketName)
	if !found {
		if err := objClient.CreateBucket(bucketName); err != nil {
			logger.Error(err, "failed to create bucket")
			return objectAccess{}, err
		}
	}

	var access objectAccess
	if objectCredentials(gitea) == credentialsAccessKey {
		if access, err = r.upsertObjectKey(ctx, gitea, objClient); err != nil {
			return access, err
		}
		// A switch from workload identity leaves a role to remove.
		if err := r.dropObjectRole(ctx, gitea, objClient); err != nil {
			return access, err
		}
	} else {
		if access.role, err = r.upsertObjectRole(ctx, gitea, objClient); err != nil {
			return access, err
		}
		// A switch from an access key leaves a user and key to remove.
		if err := r.dropObjectKey(ctx, gitea, objClient); err != nil {
			return access, err
		}
	}

	if err := r.upsertBackupStorage(ctx, gitea, objClient, buckets); err != nil {
		logger.Error(err, "failed to set up backup storage")
		return access, err
	}
	if err := r.upsertRestoreAccess(ctx, gitea, objClient); err != nil {
		logger.Error(err, "failed to set up restore access")
		return access, err
	}
	if err := r.upsertBackupTokens(ctx, gitea, objClient); err != nil {
		logger.Error(err, "failed to set up backup tokens")
		return access, err
	}

	if !controllerutil.ContainsFinalizer(gitea, objectFinalizer) || recordPrefix {
		// Patched, not updated: a held upgrade has replaced spec.image in
		// memory (guardImage), and only the finalizer and the prefix
		// annotation may be stored. The patch returns the stored spec and
		// status, which would drop the hold and what this reconcile has
		// recorded so far; both are put back.
		base := gitea.DeepCopy()
		controllerutil.RemoveFinalizer(base, objectFinalizer)
		if recordPrefix {
			delete(base.Annotations, objectPrefixAnnotation)
		}
		spec, status := gitea.Spec.DeepCopy(), gitea.Status.DeepCopy()
		controllerutil.AddFinalizer(gitea, objectFinalizer)
		err := r.Patch(ctx, gitea, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
		gitea.Spec, gitea.Status = *spec, *status
		if err != nil {
			logger.Error(err, "failed to add finalizers")
			return access, err
		}
	}
	return access, nil
}

// objectSecret returns the data of the <name>-object Secret, or nil.
func (r *ForgeReconciler) objectSecret(ctx context.Context, gitea *hyperv1.Forge) (*corev1.Secret, map[string]string, error) {
	scrt := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name + "-object", Namespace: gitea.Namespace}, scrt)
	if apierrors.IsNotFound(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	data := map[string]string{}
	for k, v := range scrt.Data {
		data[k] = string(v)
	}
	return scrt, data, nil
}

func parseTime(s string, fallback time.Time) time.Time {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return fallback
}

// upsertObjectKey keeps Gitea's access key in the <name>-object Secret, and
// rotates it on S3, GCS and Azure: a new key replaces it every keyRotation,
// and the old one is deleted (on Azure, regenerated) keyGrace later.
func (r *ForgeReconciler) upsertObjectKey(ctx context.Context, gitea *hyperv1.Forge, c hclient.ObjectClient) (objectAccess, error) {
	logger := log.FromContext(ctx)
	user := objectUserName(gitea)
	name := gitea.Name + "-object"
	now := r.now().UTC()
	scrt, data, err := r.objectSecret(ctx, gitea)
	if err != nil {
		return objectAccess{}, err
	}
	if data[objectAccessKey] == "" || data[objectSecretKey] == "" {
		logger.Info("creating object storage credentials")
		access, secret, err := c.Credentials(user, objectBucketName(gitea))
		if err != nil {
			logger.Error(err, "failed to get credentials")
			return objectAccess{}, err
		}
		data = map[string]string{objectAccessKey: access, objectSecretKey: secret, objectCreatedKey: now.Format(time.RFC3339)}
		if err := r.upsertSecret(ctx, gitea, name, data, false); err != nil {
			logger.Error(err, "failed to upsert secret object")
			return objectAccess{}, err
		}
	}
	// Minio's keys are the user's, given to the operator.
	if t := gitea.Spec.ObjectStorage.Type; t != S3 && t != GCS && t != Azure {
		return objectAccess{access: data[objectAccessKey], secret: data[objectSecretKey]}, nil
	}

	// Secrets from before rotation have no created key.
	var made time.Time
	if scrt != nil {
		made = scrt.CreationTimestamp.UTC()
	}
	created := parseTime(data[objectCreatedKey], made)
	current := objectAccess{access: data[objectAccessKey], secret: data[objectSecretKey]}
	// Rotation failing leaves Gitea on a working key, so it warns and retries
	// rather than failing the reconcile.
	retry := func(what string, err error) (objectAccess, error) {
		logger.Error(err, what)
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeWarning, "RotationFailed",
			"ObjectKeyRotate", "%s: %v; retrying in %s", what, err, rotationRetry)
		current.requeue = rotationRetry
		return current, nil
	}
	if previous := data[objectPreviousKey]; previous != "" {
		rotated := parseTime(data[objectRotatedKey], created)
		if now.Sub(rotated) >= keyGrace {
			if err := c.DeleteKey(user, previous); err != nil {
				return retry("failed to delete the replaced object storage key", err)
			}
			delete(data, objectPreviousKey)
			delete(data, objectRotatedKey)
			if err := r.upsertSecret(ctx, gitea, name, data, false); err != nil {
				return objectAccess{}, err
			}
		}
	}
	if data[objectPreviousKey] == "" && now.Sub(created) >= keyRotation {
		access, secret, err := c.NewKey(user, data[objectAccessKey])
		if err != nil {
			return retry("failed to rotate the object storage key", err)
		}
		stamp := now.Format(time.RFC3339)
		data = map[string]string{
			objectAccessKey: access, objectSecretKey: secret, objectCreatedKey: stamp,
			objectPreviousKey: data[objectAccessKey], objectRotatedKey: stamp,
		}
		if err := r.upsertSecret(ctx, gitea, name, data, false); err != nil {
			return objectAccess{}, err
		}
		created = now
		r.Recorder.Eventf(gitea, nil, corev1.EventTypeNormal, "Rotated",
			"ObjectKeyRotate", "Object storage key rotated; the old key is deleted in %s", keyGrace)
	}

	next := created.Add(keyRotation).Sub(now)
	if data[objectPreviousKey] != "" {
		next = min(next, parseTime(data[objectRotatedKey], now).Add(keyGrace).Sub(now))
	}
	return objectAccess{
		access:  data[objectAccessKey],
		secret:  data[objectSecretKey],
		requeue: max(next, time.Minute),
	}, nil
}

// dropObjectKey removes the user and key of a Gitea that no longer uses an
// access key.
func (r *ForgeReconciler) dropObjectKey(ctx context.Context, gitea *hyperv1.Forge, c hclient.ObjectClient) error {
	scrt, _, err := r.objectSecret(ctx, gitea)
	if err != nil || scrt == nil {
		return err
	}
	if err := c.DeleteUser(objectUserName(gitea)); err != nil {
		return fmt.Errorf("delete object storage user: %w", err)
	}
	r.Recorder.Eventf(gitea, scrt, corev1.EventTypeNormal, "Deleting",
		"ObjectKeyDelete", "Object storage key removed; Gitea uses %s", objectCredentials(gitea))
	return client.IgnoreNotFound(r.Delete(ctx, scrt))
}

func (r *ForgeReconciler) roleOpts(gitea *hyperv1.Forge) *hclient.RoleOpts {
	opts := &hclient.RoleOpts{
		Name:           objectUserName(gitea),
		Bucket:         objectBucketName(gitea),
		Namespace:      gitea.Namespace,
		ServiceAccount: gitea.Name,
		OIDCIssuer:     r.OIDCIssuer,
		RoleARN:        gitea.Spec.ObjectStorage.RoleARN,
	}
	if objectCredentials(gitea) == credentialsPodIdentity {
		opts.Cluster = r.EKSClusterName
		opts.ClusterRegion = r.EKSClusterRegion
	}
	return opts
}

func (r *ForgeReconciler) giteaSa(ctx context.Context, gitea *hyperv1.Forge) (*corev1.ServiceAccount, error) {
	sa := &corev1.ServiceAccount{}
	err := r.Get(ctx, types.NamespacedName{Name: gitea.Name, Namespace: gitea.Namespace}, sa)
	return sa, err
}

// upsertObjectRole binds an IAM role to Gitea's ServiceAccount, through IRSA
// or EKS Pod Identity, and returns its ARN.
func (r *ForgeReconciler) upsertObjectRole(ctx context.Context, gitea *hyperv1.Forge, c hclient.ObjectClient) (string, error) {
	mode := objectCredentials(gitea)
	wi, ok := c.(hclient.WorkloadIdentity)
	if !ok {
		return "", fmt.Errorf("%s needs object storage type s3", mode)
	}
	if mode == credentialsPodIdentity && r.EKSClusterName == "" {
		return "", errors.New("podIdentity needs the operator's --eks-cluster-name")
	}
	opts := r.roleOpts(gitea)
	sum := sha256.Sum256([]byte(strings.Join([]string{
		mode, opts.Name, opts.Bucket, opts.OIDCIssuer, opts.Cluster, opts.ClusterRegion, opts.RoleARN,
		gitea.Spec.ObjectStorage.KMSKey, hclient.BucketConfigVersion, hclient.AWS.PermissionsBoundary,
	}, "\x00")))
	hash := hex.EncodeToString(sum[:])

	sa, err := r.giteaSa(ctx, gitea)
	if err != nil {
		return "", err
	}
	if arn := sa.Annotations[objectRoleAnnotation]; arn != "" && sa.Annotations[objectRoleHashAnnotation] == hash {
		return arn, nil
	}
	arn, err := wi.EnsureRole(opts)
	if err != nil {
		return "", fmt.Errorf("%s role: %w", mode, err)
	}
	if sa.Annotations == nil {
		sa.Annotations = map[string]string{}
	}
	sa.Annotations[objectRoleAnnotation] = arn
	sa.Annotations[objectRoleHashAnnotation] = hash
	// EKS's webhook gives a pod IRSA credentials when its ServiceAccount has
	// this annotation; Pod Identity is bound by the association instead.
	if mode == credentialsIRSA {
		sa.Annotations[irsaRoleAnnotation] = arn
	} else {
		delete(sa.Annotations, irsaRoleAnnotation)
	}
	r.Recorder.Eventf(gitea, sa, corev1.EventTypeNormal, "Updating",
		"ObjectRoleBind", "ServiceAccount %s uses role %s through %s", sa.Name, arn, mode)
	return arn, r.Update(ctx, sa)
}

// ownedRole is the role an earlier upsertObjectRole bound, as opts for
// deleting it: the role is the operator's when it has the operator's name.
func (r *ForgeReconciler) ownedRole(gitea *hyperv1.Forge, arn string) *hclient.RoleOpts {
	opts := r.roleOpts(gitea)
	opts.Cluster, opts.ClusterRegion = r.EKSClusterName, r.EKSClusterRegion
	opts.RoleARN = arn
	if strings.HasSuffix(arn, ":role/"+opts.Name) {
		opts.RoleARN = ""
	}
	return opts
}

// dropObjectRole removes the role of a Gitea that went back to an access key.
func (r *ForgeReconciler) dropObjectRole(ctx context.Context, gitea *hyperv1.Forge, c hclient.ObjectClient) error {
	sa, err := r.giteaSa(ctx, gitea)
	if err != nil {
		return client.IgnoreNotFound(err)
	}
	arn := sa.Annotations[objectRoleAnnotation]
	if arn == "" {
		return nil
	}
	if wi, ok := c.(hclient.WorkloadIdentity); ok {
		if err := wi.DeleteRole(r.ownedRole(gitea, arn)); err != nil {
			return fmt.Errorf("delete object storage role: %w", err)
		}
	}
	delete(sa.Annotations, objectRoleAnnotation)
	delete(sa.Annotations, objectRoleHashAnnotation)
	// The IRSA annotation is the operator's only while it names the role;
	// otherwise it came from spec.serviceAccountAnnotations, which
	// upsertGiteaSa has already applied.
	if sa.Annotations[irsaRoleAnnotation] == arn {
		delete(sa.Annotations, irsaRoleAnnotation)
	}
	return r.Update(ctx, sa)
}

func (r *ForgeReconciler) deleteObject(ctx context.Context, gitea *hyperv1.Forge) error {
	logger := log.FromContext(ctx)
	bucketName := objectBucketName(gitea)
	userName := objectUserName(gitea)

	objClient, err := r.objectClient(ctx, objectStorageOpts(gitea))
	if err != nil {
		logger.Error(err, "failed to create object client")
		return err
	}
	// The backup bucket and its backups outlive the Gitea; only Gitea's
	// access to them goes.
	if err := r.revokeBackupStorage(ctx, gitea, objClient); err != nil {
		logger.Error(err, "failed to revoke backup access")
		return err
	}
	if err := r.revokeRestoreAccess(ctx, gitea, objClient); err != nil {
		logger.Error(err, "failed to revoke restore access")
		return err
	}
	if err := objClient.DeleteUser(userName); err != nil {
		logger.Error(err, "failed to delete user", "user", userName)
		return err
	}
	if wi, ok := objClient.(hclient.WorkloadIdentity); ok {
		// The ServiceAccount may already be gone; the spec says the rest.
		var opts *hclient.RoleOpts
		if sa, err := r.giteaSa(ctx, gitea); err == nil && sa.Annotations[objectRoleAnnotation] != "" {
			opts = r.ownedRole(gitea, sa.Annotations[objectRoleAnnotation])
		} else if objectCredentials(gitea) != credentialsAccessKey {
			opts = r.roleOpts(gitea)
		}
		if opts != nil {
			if err := wi.DeleteRole(opts); err != nil {
				logger.Error(err, "failed to delete role", "role", opts.Name)
				return err
			}
		}
	}
	if err := objClient.DeleteBucket(bucketName); err != nil {
		logger.Error(err, "failed to delete bucket", "bucket", bucketName)
		return err
	}
	return nil
}
