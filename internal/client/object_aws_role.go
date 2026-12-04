package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// rolePolicyName is the inline policy on the role that grants the bucket.
const rolePolicyName = "bucket-access"

var _ WorkloadIdentity = (*AWSObjectClient)(nil)

// EnsureRole implements WorkloadIdentity with IRSA, or with EKS Pod Identity
// when opts.Cluster is set.
func (a *AWSObjectClient) EnsureRole(opts *RoleOpts) (string, error) {
	arn := opts.RoleARN
	if arn == "" {
		var err error
		if arn, err = a.ensureRole(opts); err != nil {
			return "", err
		}
	}
	if opts.Cluster != "" {
		if err := a.ensurePodIdentity(opts, arn); err != nil {
			return "", fmt.Errorf("pod identity association: %w", err)
		}
	}
	return arn, nil
}

func (a *AWSObjectClient) ensureRole(opts *RoleOpts) (string, error) {
	trust, err := a.trustPolicy(opts)
	if err != nil {
		return "", err
	}
	keyARN, err := a.bucketKey(opts.Bucket, false)
	if err != nil {
		return "", fmt.Errorf("bucket key: %w", err)
	}
	access, err := bucketAccess(opts.Bucket, keyARN)
	if err != nil {
		return "", err
	}
	var arn string
	role, err := a.iam.GetRole(a.ctx, &iam.GetRoleInput{RoleName: &opts.Name})
	var missing *iamtypes.NoSuchEntityException
	switch {
	case errors.As(err, &missing):
		in := &iam.CreateRoleInput{
			RoleName:                 &opts.Name,
			AssumeRolePolicyDocument: &trust,
			Description:              aws.String(namePrefix(a.prefix) + ": lets Gitea " + opts.Namespace + "/" + opts.ServiceAccount + " use its bucket"),
			Tags:                     []iamtypes.Tag{{Key: aws.String(tagKey(a.prefix, "bucket")), Value: aws.String(opts.Bucket)}},
		}
		if a.boundary != "" {
			in.PermissionsBoundary = &a.boundary
		}
		out, err := a.iam.CreateRole(a.ctx, in)
		if err != nil {
			return "", err
		}
		arn = aws.ToString(out.Role.Arn)
	case err != nil:
		return "", err
	default:
		// A role made before the boundary was configured gets it first: the
		// operator's policy only lets it change bounded roles.
		if a.boundary != "" && roleBoundary(role.Role) != a.boundary {
			if _, err := a.iam.PutRolePermissionsBoundary(a.ctx, &iam.PutRolePermissionsBoundaryInput{
				RoleName: &opts.Name, PermissionsBoundary: &a.boundary,
			}); err != nil {
				return "", err
			}
		}
		// Keep the trust current, e.g. after switching IRSA to Pod Identity.
		if _, err := a.iam.UpdateAssumeRolePolicy(a.ctx, &iam.UpdateAssumeRolePolicyInput{
			RoleName: &opts.Name, PolicyDocument: &trust,
		}); err != nil {
			return "", err
		}
		arn = aws.ToString(role.Role.Arn)
	}
	if _, err := a.iam.PutRolePolicy(a.ctx, &iam.PutRolePolicyInput{
		RoleName: &opts.Name, PolicyName: aws.String(rolePolicyName), PolicyDocument: &access,
	}); err != nil {
		return "", err
	}
	return arn, nil
}

// roleBoundary is the ARN of role's permissions boundary, or "".
func roleBoundary(role *iamtypes.Role) string {
	if role == nil || role.PermissionsBoundary == nil {
		return ""
	}
	return aws.ToString(role.PermissionsBoundary.PermissionsBoundaryArn)
}

// trustPolicy lets only Gitea's ServiceAccount assume the role.
func (a *AWSObjectClient) trustPolicy(opts *RoleOpts) (string, error) {
	id, err := a.sts.GetCallerIdentity(a.ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", err
	}
	account := aws.ToString(id.Account)
	var statement policyStatement
	if opts.Cluster != "" {
		statement = policyStatement{
			Sid:       "EKSPodIdentity",
			Effect:    allow,
			Principal: map[string]string{"Service": "pods.eks.amazonaws.com"},
			Action:    []string{"sts:AssumeRole", "sts:TagSession"},
			Condition: map[string]any{
				"StringEquals": map[string]string{"aws:SourceAccount": account},
				"ArnEquals": map[string]string{
					"aws:SourceArn": "arn:aws:eks:" + a.clusterRegion(opts) + ":" + account + ":cluster/" + opts.Cluster,
				},
			},
		}
	} else {
		if opts.OIDCIssuer == "" {
			return "", errors.New("IRSA needs the cluster's OIDC issuer, which the operator could not detect")
		}
		provider := strings.TrimPrefix(opts.OIDCIssuer, "https://")
		providerARN := "arn:aws:iam::" + account + ":oidc-provider/" + provider
		if _, err := a.iam.GetOpenIDConnectProvider(a.ctx, &iam.GetOpenIDConnectProviderInput{
			OpenIDConnectProviderArn: &providerARN,
		}); err != nil {
			return "", fmt.Errorf("IRSA needs the cluster's OIDC provider %s registered in IAM: %w", provider, err)
		}
		statement = policyStatement{
			Sid:       "IRSA",
			Effect:    allow,
			Principal: map[string]string{"Federated": providerARN},
			Action:    []string{"sts:AssumeRoleWithWebIdentity"},
			Condition: map[string]any{"StringEquals": map[string]string{
				provider + ":sub": "system:serviceaccount:" + opts.Namespace + ":" + opts.ServiceAccount,
				provider + ":aud": "sts.amazonaws.com",
			}},
		}
	}
	doc, err := json.Marshal(policyDocument{Version: policyVersion, Statement: []policyStatement{statement}})
	return string(doc), err
}

func (a *AWSObjectClient) clusterRegion(opts *RoleOpts) string {
	if opts.ClusterRegion != "" {
		return opts.ClusterRegion
	}
	return a.region
}

func (a *AWSObjectClient) inClusterRegion(opts *RoleOpts) func(*eks.Options) {
	return func(o *eks.Options) { o.Region = a.clusterRegion(opts) }
}

func (a *AWSObjectClient) podIdentityAssociations(opts *RoleOpts) ([]ekstypes.PodIdentityAssociationSummary, error) {
	out, err := a.eks.ListPodIdentityAssociations(a.ctx, &eks.ListPodIdentityAssociationsInput{
		ClusterName:    &opts.Cluster,
		Namespace:      &opts.Namespace,
		ServiceAccount: &opts.ServiceAccount,
	}, a.inClusterRegion(opts))
	if err != nil {
		return nil, err
	}
	return out.Associations, nil
}

func (a *AWSObjectClient) ensurePodIdentity(opts *RoleOpts, roleARN string) error {
	existing, err := a.podIdentityAssociations(opts)
	if err != nil {
		return err
	}
	// A ServiceAccount has at most one association.
	if len(existing) > 0 {
		_, err := a.eks.UpdatePodIdentityAssociation(a.ctx, &eks.UpdatePodIdentityAssociationInput{
			ClusterName:   &opts.Cluster,
			AssociationId: existing[0].AssociationId,
			RoleArn:       &roleARN,
		}, a.inClusterRegion(opts))
		return err
	}
	_, err = a.eks.CreatePodIdentityAssociation(a.ctx, &eks.CreatePodIdentityAssociationInput{
		ClusterName:    &opts.Cluster,
		Namespace:      &opts.Namespace,
		ServiceAccount: &opts.ServiceAccount,
		RoleArn:        &roleARN,
		Tags:           map[string]string{tagKey(a.prefix, "bucket"): opts.Bucket},
	}, a.inClusterRegion(opts))
	return err
}

// DeleteRole implements WorkloadIdentity. A role given by RoleARN is the
// user's, and is left alone.
func (a *AWSObjectClient) DeleteRole(opts *RoleOpts) error {
	if opts.Cluster != "" {
		existing, err := a.podIdentityAssociations(opts)
		var gone *ekstypes.ResourceNotFoundException
		if err != nil && !errors.As(err, &gone) {
			return err
		}
		for _, assoc := range existing {
			_, err := a.eks.DeletePodIdentityAssociation(a.ctx, &eks.DeletePodIdentityAssociationInput{
				ClusterName: &opts.Cluster, AssociationId: assoc.AssociationId,
			}, a.inClusterRegion(opts))
			if err != nil && !errors.As(err, &gone) {
				return err
			}
		}
	}
	if opts.RoleARN != "" {
		return nil
	}
	var missing *iamtypes.NoSuchEntityException
	// IAM won't delete a role with inline policies, including the backup
	// and restore buckets'.
	for _, policy := range []string{rolePolicyName, roleBackupPolicyName, roleRestorePolicyName} {
		if _, err := a.iam.DeleteRolePolicy(a.ctx, &iam.DeleteRolePolicyInput{
			RoleName: &opts.Name, PolicyName: aws.String(policy),
		}); err != nil && !errors.As(err, &missing) {
			return err
		}
	}
	if _, err := a.iam.DeleteRole(a.ctx, &iam.DeleteRoleInput{RoleName: &opts.Name}); err != nil && !errors.As(err, &missing) {
		return err
	}
	return nil
}
