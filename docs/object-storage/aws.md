# Object storage on AWS (S3)

```yaml
spec:
  objectStorage:
    type: s3
    region: us-east-2          # defaults to AWS_REGION, then us-east-1
    credentials: accessKey     # or irsa, podIdentity
```

For each Gitea the operator creates:

- an S3 bucket, `forge-operator-<name>-<namespace>-<host>` (shortened with a
  hash when that's too long), that blocks public access, keeps versions,
  denies plain HTTP, and is encrypted with SSE-KMS;
- a KMS key with yearly rotation and the alias `alias/forge-operator/<bucket>`,
  tagged `forge-operator/bucket`, unless `kmsKey` is set;
- with `credentials: accessKey`, an IAM user `forge-operator-<name>-<namespace>`
  with a managed policy of the same name for that bucket and key only, and an
  access key that rotates weekly;
- with `irsa` or `podIdentity`, an IAM role of that name instead, trusting
  Gitea's ServiceAccount, unless `roleArn` names your own role. `podIdentity`
  also creates the EKS Pod Identity association, and needs the operator's
  `--eks-cluster-name`;
- with `spec.backup`, a backup bucket `forge-operator-backup-...` and a
  `-backup` policy that lets Gitea write to it but not delete from it.

## Setting up

Pick one way to create the operator's identity:

| | What it creates | |
|---|---|---|
| [Terraform](#with-terraform) | the role, policy and boundary, and the Pod Identity association or IRSA trust | `terraform/aws`, outside the cluster |
| [The chart, with ACK](#with-the-chart-and-ack) | the same, as ACK resources in the operator's release | needs the ACK IAM controller, and the EKS one for Pod Identity |
| [By hand](#by-hand) | from the policies below | |

Each sets the operator's flags too: `--aws-permissions-boundary`, and
`--eks-cluster-name` and `--eks-cluster-region` when Gitea may use Pod
Identity.

### With Terraform

```hcl
module "forge_operator" {
  # Pin ref to the release of the operator you install.
  source = "github.com/hyperspike/forge-operator//terraform/aws?ref=main"

  cluster_name = "my-eks"           # Pod Identity, for the operator and for Gitea
  # identity          = "irsa"      # or IRSA, with the cluster's OIDC provider:
  # oidc_provider_arn = aws_iam_openid_connect_provider.eks.arn
}

resource "helm_release" "forge_operator" {
  name             = "forge-operator"
  namespace        = "forge-operator-system"
  create_namespace = true
  repository       = "oci://ghcr.io/hyperspike/charts"
  chart            = "forge-operator"
  values           = [yamlencode(module.forge_operator.helm_values)]
}
```

Pod Identity needs the `eks-pod-identity-agent` add-on. The module's
variables are in [`terraform/aws/variables.tf`](../../terraform/aws/variables.tf):
`namespace` and `service_account` follow the release, and
`role_permissions_boundary` puts a boundary of your organisation's on the
operator's own role.

### With the chart and ACK

With [AWS Controllers for Kubernetes](https://aws-controllers-k8s.github.io/community/)
running in the cluster, the chart creates the identity itself:

```yaml
# values.yaml
cloud:
  aws:
    ack:
      enabled: true
      accountID: "111122223333"   # quoted: account IDs can start with 0
      clusterName: my-eks
      clusterRegion: us-east-2
      identity: podIdentity        # or irsa, with oidcProvider set
```

It renders the boundary and the operator's policy as `iam.services.k8s.aws`
`Policy` resources, the role as a `Role`, and with `podIdentity` an
`eks.services.k8s.aws` `PodIdentityAssociation`, which needs the ACK EKS
controller. With `irsa` it annotates the operator's ServiceAccount with the
role instead. The ACK controllers need permission to create IAM roles and
policies, which is more than the operator gets: run them where only cluster
administrators can create their resources.

### By hand

Create the boundary and the operator's policy from the documents
[below](#the-operators-policy), replacing `${partition}` (`aws`),
`${account_id}`, `${boundary_arn}`, and `${eks_region}` and `${cluster_name}`
with the cluster's, or dropping the two `PodIdentity` statements if Gitea
won't use Pod Identity. Attach the policy to a role named outside
`forge-operator-*`, and give it to the operator's ServiceAccount
(`forge-operator-controller-manager` in the namespace you installed it in)
through EKS Pod Identity, or IRSA with the chart's annotation:

```yaml
serviceAccount:
  annotations:
    eks.amazonaws.com/role-arn: arn:aws:iam::111122223333:role/forge-operator
manager:
  args:
  - --aws-permissions-boundary=arn:aws:iam::111122223333:policy/ForgeOperatorBoundary
```

## The operator's policy

The operator creates IAM users and roles, so without care its policy would
let it create a role with any permissions and hand it to a pod. Three things
stop that:

- **Names.** Everything the operator creates is named `forge-operator-*`,
  and the policy only reaches those names. Name the operator's own role and
  the boundary outside that prefix, or it could change them.
- **A permissions boundary.** With `--aws-permissions-boundary`, every IAM
  user and role the operator creates gets the boundary policy, which allows
  only object access to `forge-operator-*` buckets and their keys through S3.
  The operator's policy only lets it create users and roles with that
  boundary, attach policies to them, or change them, so whatever it grants,
  Gitea can't reach past the boundary. It can't change or remove the
  boundary either.
- **Conditions.** Users may only be given `forge-operator-*` policies; roles
  may only be passed to EKS Pod Identity; keys may only be created tagged
  `forge-operator/bucket`, and only keys with that tag rotated, aliased or
  deleted.

Giteas whose storage was created before the project was renamed from
gitea-operator keep their `gitea-operator-*` names, so the policies allow
both prefixes. The test `TestAWSOperatorPolicy` runs every AWS call the
operator makes against these documents.

The operator's policy,
[`terraform/aws/policies/operator.json`](../../terraform/aws/policies/operator.json):

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "Buckets",
      "Effect": "Allow",
      "Action": [
        "s3:CreateBucket",
        "s3:DeleteBucket",
        "s3:ListBucket",
        "s3:ListBucketVersions",
        "s3:DeleteObject",
        "s3:DeleteObjectVersion",
        "s3:PutBucketPublicAccessBlock",
        "s3:PutBucketVersioning",
        "s3:PutEncryptionConfiguration",
        "s3:PutBucketPolicy",
        "s3:PutLifecycleConfiguration",
        "s3:PutBucketTagging"
      ],
      "Resource": [
        "arn:${partition}:s3:::forge-operator-*",
        "arn:${partition}:s3:::forge-operator-*/*",
        "arn:${partition}:s3:::gitea-operator-*",
        "arn:${partition}:s3:::gitea-operator-*/*"
      ]
    },
    {
      "Sid": "List",
      "Effect": "Allow",
      "Action": [
        "s3:ListAllMyBuckets",
        "iam:ListUsers",
        "iam:ListPolicies"
      ],
      "Resource": "*"
    },
    {
      "Sid": "BoundedUsers",
      "Effect": "Allow",
      "Action": [
        "iam:CreateUser",
        "iam:PutUserPermissionsBoundary"
      ],
      "Resource": [
        "arn:${partition}:iam::${account_id}:user/forge-operator-*",
        "arn:${partition}:iam::${account_id}:user/gitea-operator-*"
      ],
      "Condition": {
        "StringEquals": {
          "iam:PermissionsBoundary": "${boundary_arn}"
        }
      }
    },
    {
      "Sid": "GrantBoundedUsers",
      "Effect": "Allow",
      "Action": "iam:AttachUserPolicy",
      "Resource": [
        "arn:${partition}:iam::${account_id}:user/forge-operator-*",
        "arn:${partition}:iam::${account_id}:user/gitea-operator-*"
      ],
      "Condition": {
        "StringEquals": {
          "iam:PermissionsBoundary": "${boundary_arn}"
        },
        "ArnLike": {
          "iam:PolicyARN": [
            "arn:${partition}:iam::${account_id}:policy/forge-operator-*",
            "arn:${partition}:iam::${account_id}:policy/gitea-operator-*"
          ]
        }
      }
    },
    {
      "Sid": "Users",
      "Effect": "Allow",
      "Action": [
        "iam:DeleteUser",
        "iam:CreateAccessKey",
        "iam:DeleteAccessKey",
        "iam:ListAccessKeys",
        "iam:DetachUserPolicy"
      ],
      "Resource": [
        "arn:${partition}:iam::${account_id}:user/forge-operator-*",
        "arn:${partition}:iam::${account_id}:user/gitea-operator-*"
      ]
    },
    {
      "Sid": "Policies",
      "Effect": "Allow",
      "Action": [
        "iam:CreatePolicy",
        "iam:DeletePolicy",
        "iam:CreatePolicyVersion",
        "iam:DeletePolicyVersion",
        "iam:GetPolicyVersion",
        "iam:ListPolicyVersions"
      ],
      "Resource": [
        "arn:${partition}:iam::${account_id}:policy/forge-operator-*",
        "arn:${partition}:iam::${account_id}:policy/gitea-operator-*"
      ]
    },
    {
      "Sid": "BoundedRoles",
      "Effect": "Allow",
      "Action": [
        "iam:CreateRole",
        "iam:PutRolePermissionsBoundary",
        "iam:PutRolePolicy",
        "iam:UpdateAssumeRolePolicy"
      ],
      "Resource": [
        "arn:${partition}:iam::${account_id}:role/forge-operator-*",
        "arn:${partition}:iam::${account_id}:role/gitea-operator-*"
      ],
      "Condition": {
        "StringEquals": {
          "iam:PermissionsBoundary": "${boundary_arn}"
        }
      }
    },
    {
      "Sid": "Roles",
      "Effect": "Allow",
      "Action": [
        "iam:GetRole",
        "iam:TagRole",
        "iam:DeleteRolePolicy",
        "iam:DeleteRole"
      ],
      "Resource": [
        "arn:${partition}:iam::${account_id}:role/forge-operator-*",
        "arn:${partition}:iam::${account_id}:role/gitea-operator-*"
      ]
    },
    {
      "Sid": "IRSAIssuer",
      "Effect": "Allow",
      "Action": "iam:GetOpenIDConnectProvider",
      "Resource": "arn:${partition}:iam::${account_id}:oidc-provider/*"
    },
    {
      "Sid": "PodIdentityPassRole",
      "Effect": "Allow",
      "Action": "iam:PassRole",
      "Resource": [
        "arn:${partition}:iam::${account_id}:role/forge-operator-*",
        "arn:${partition}:iam::${account_id}:role/gitea-operator-*"
      ],
      "Condition": {
        "StringEquals": {
          "iam:PassedToService": "pods.eks.amazonaws.com"
        }
      }
    },
    {
      "Sid": "PodIdentity",
      "Effect": "Allow",
      "Action": [
        "eks:CreatePodIdentityAssociation",
        "eks:ListPodIdentityAssociations",
        "eks:UpdatePodIdentityAssociation",
        "eks:DeletePodIdentityAssociation",
        "eks:TagResource"
      ],
      "Resource": [
        "arn:${partition}:eks:${eks_region}:${account_id}:cluster/${cluster_name}",
        "arn:${partition}:eks:${eks_region}:${account_id}:podidentityassociation/${cluster_name}/*"
      ]
    },
    {
      "Sid": "CreateKeys",
      "Effect": "Allow",
      "Action": [
        "kms:CreateKey",
        "kms:TagResource"
      ],
      "Resource": "*",
      "Condition": {
        "ForAnyValue:StringEquals": {
          "aws:TagKeys": [
            "forge-operator/bucket",
            "gitea-operator/bucket"
          ]
        }
      }
    },
    {
      "Sid": "DescribeKeys",
      "Effect": "Allow",
      "Action": "kms:DescribeKey",
      "Resource": "arn:${partition}:kms:*:${account_id}:key/*"
    },
    {
      "Sid": "KeyAliases",
      "Effect": "Allow",
      "Action": [
        "kms:CreateAlias",
        "kms:DeleteAlias"
      ],
      "Resource": [
        "arn:${partition}:kms:*:${account_id}:alias/forge-operator/*",
        "arn:${partition}:kms:*:${account_id}:alias/gitea-operator/*"
      ]
    },
    {
      "Sid": "BucketKeys",
      "Effect": "Allow",
      "Action": [
        "kms:CreateAlias",
        "kms:DeleteAlias",
        "kms:EnableKeyRotation",
        "kms:ScheduleKeyDeletion"
      ],
      "Resource": "arn:${partition}:kms:*:${account_id}:key/*",
      "Condition": {
        "Null": {
          "aws:ResourceTag/forge-operator/bucket": "false"
        }
      }
    },
    {
      "Sid": "LegacyBucketKeys",
      "Effect": "Allow",
      "Action": [
        "kms:CreateAlias",
        "kms:DeleteAlias",
        "kms:EnableKeyRotation",
        "kms:ScheduleKeyDeletion"
      ],
      "Resource": "arn:${partition}:kms:*:${account_id}:key/*",
      "Condition": {
        "Null": {
          "aws:ResourceTag/gitea-operator/bucket": "false"
        }
      }
    },
    {
      "Sid": "KeepTheBoundary",
      "Effect": "Deny",
      "Action": [
        "iam:CreatePolicyVersion",
        "iam:DeletePolicy",
        "iam:DeletePolicyVersion",
        "iam:SetDefaultPolicyVersion"
      ],
      "Resource": "${boundary_arn}"
    },
    {
      "Sid": "KeepBoundaries",
      "Effect": "Deny",
      "Action": [
        "iam:DeleteUserPermissionsBoundary",
        "iam:DeleteRolePermissionsBoundary"
      ],
      "Resource": "*"
    }
  ]
}
```

The boundary,
[`terraform/aws/policies/boundary.json`](../../terraform/aws/policies/boundary.json):

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "Buckets",
      "Effect": "Allow",
      "Action": [
        "s3:ListBucket",
        "s3:ListBucketMultipartUploads",
        "s3:GetBucketLocation"
      ],
      "Resource": [
        "arn:${partition}:s3:::forge-operator-*",
        "arn:${partition}:s3:::gitea-operator-*"
      ]
    },
    {
      "Sid": "Objects",
      "Effect": "Allow",
      "Action": [
        "s3:*Object",
        "s3:AbortMultipartUpload",
        "s3:ListMultipartUploadParts"
      ],
      "Resource": [
        "arn:${partition}:s3:::forge-operator-*/*",
        "arn:${partition}:s3:::gitea-operator-*/*"
      ]
    },
    {
      "Sid": "BucketKeysThroughS3",
      "Effect": "Allow",
      "Action": [
        "kms:Decrypt",
        "kms:GenerateDataKey"
      ],
      "Resource": "*",
      "Condition": {
        "StringLike": {
          "kms:ViaService": "s3.*.amazonaws.com"
        }
      }
    }
  ]
}
```

With `roleArn` set to your own role and `podIdentity`, the operator also
needs `iam:PassRole` on that role. With `kmsKey` set to your own key, the
operator needs `kms:DescribeKey` on it, and the IAM user or role the operator
makes for Gitea is granted it through its policy, so the key's policy must
allow IAM policies in the account to grant access (the default key policy
does).

What the policy can't narrow: `kms:TagResource` is needed to tag a key as it
is created, and IAM can't tell that apart from tagging an existing key, so
the operator could tag another key in the account `forge-operator/bucket`
and then schedule its deletion. Keys that matter should have key policies
that don't defer to IAM, or a service control policy denying that tag on
them.

## Adding the boundary to an existing installation

Users and roles made before `--aws-permissions-boundary` was set have no
boundary, and the new policy won't let the operator grant them anything
until they do. Roll it out in two steps:

1. Create the boundary policy, and set `--aws-permissions-boundary` while the
   operator still has its old policy. The operator puts the boundary on each
   role at its next reconcile, and on each IAM user the next time it grants
   it a policy: when its key is recreated or its backups are turned on. To
   do the users at once:

   ```sh
   for u in $(aws iam list-users --query 'Users[?starts_with(UserName, `forge-operator-`) || starts_with(UserName, `gitea-operator-`)].UserName' --output text); do
     aws iam put-user-permissions-boundary --user-name "$u" \
       --permissions-boundary arn:aws:iam::111122223333:policy/ForgeOperatorBoundary
   done
   ```

2. Replace the operator's policy with the one above.
