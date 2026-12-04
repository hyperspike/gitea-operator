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
  unless `kmsKey` is set;
- with `credentials: accessKey`, an IAM user `forge-operator-<name>-<namespace>`
  with a managed policy of the same name for that bucket and key only, and an
  access key that rotates weekly;
- with `irsa` or `podIdentity`, an IAM role of that name instead, trusting
  Gitea's ServiceAccount, unless `roleArn` names your own role. `podIdentity`
  also creates the EKS Pod Identity association, and needs the operator's
  `--eks-cluster-name`;
- with `spec.backup`, a backup bucket `forge-operator-backup-...` and a
  `-backup` policy that lets Gitea write to it but not delete from it.

## The operator's identity

Give the operator's ServiceAccount (`forge-operator-controller-manager` in
the namespace you installed it in) a role through IRSA or EKS Pod Identity,
and set the annotation for IRSA through the chart:

```yaml
serviceAccount:
  annotations:
    eks.amazonaws.com/role-arn: arn:aws:iam::111122223333:role/forge-operator
```

## The operator's policy

Everything the operator creates is named `forge-operator-*`, so most
statements can be limited to those names. Giteas whose storage was created
before the project was renamed from gitea-operator keep their
`gitea-operator-*` names, so the policy allows both; drop the
`gitea-operator` entries if you never ran a release from before the rename. Replace `111122223333` with your
account ID, and `CLUSTER` and `REGION` with the EKS cluster's, or drop the
`EKS` statement if you don't use `podIdentity`.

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
        "arn:aws:s3:::forge-operator-*", "arn:aws:s3:::forge-operator-*/*",
        "arn:aws:s3:::gitea-operator-*", "arn:aws:s3:::gitea-operator-*/*"
      ]
    },
    {
      "Sid": "ListBuckets",
      "Effect": "Allow",
      "Action": ["s3:ListAllMyBuckets", "iam:ListUsers", "iam:ListPolicies"],
      "Resource": "*"
    },
    {
      "Sid": "Users",
      "Effect": "Allow",
      "Action": [
        "iam:CreateUser",
        "iam:DeleteUser",
        "iam:CreateAccessKey",
        "iam:DeleteAccessKey",
        "iam:ListAccessKeys",
        "iam:AttachUserPolicy",
        "iam:DetachUserPolicy"
      ],
      "Resource": [
        "arn:aws:iam::111122223333:user/forge-operator-*",
        "arn:aws:iam::111122223333:user/gitea-operator-*"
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
        "arn:aws:iam::111122223333:policy/forge-operator-*",
        "arn:aws:iam::111122223333:policy/gitea-operator-*"
      ]
    },
    {
      "Sid": "Roles",
      "Effect": "Allow",
      "Action": [
        "iam:CreateRole",
        "iam:TagRole",
        "iam:GetRole",
        "iam:UpdateAssumeRolePolicy",
        "iam:PutRolePolicy",
        "iam:DeleteRolePolicy",
        "iam:DeleteRole",
        "iam:PassRole"
      ],
      "Resource": [
        "arn:aws:iam::111122223333:role/forge-operator-*",
        "arn:aws:iam::111122223333:role/gitea-operator-*"
      ]
    },
    {
      "Sid": "IRSAIssuer",
      "Effect": "Allow",
      "Action": "iam:GetOpenIDConnectProvider",
      "Resource": "arn:aws:iam::111122223333:oidc-provider/*"
    },
    {
      "Sid": "EKS",
      "Effect": "Allow",
      "Action": [
        "eks:CreatePodIdentityAssociation",
        "eks:ListPodIdentityAssociations",
        "eks:UpdatePodIdentityAssociation",
        "eks:DeletePodIdentityAssociation",
        "eks:TagResource"
      ],
      "Resource": [
        "arn:aws:eks:REGION:111122223333:cluster/CLUSTER",
        "arn:aws:eks:REGION:111122223333:podidentityassociation/CLUSTER/*"
      ]
    },
    {
      "Sid": "CreateKeys",
      "Effect": "Allow",
      "Action": "kms:CreateKey",
      "Resource": "*"
    },
    {
      "Sid": "Keys",
      "Effect": "Allow",
      "Action": [
        "kms:TagResource",
        "kms:DescribeKey",
        "kms:EnableKeyRotation",
        "kms:ScheduleKeyDeletion",
        "kms:CreateAlias",
        "kms:DeleteAlias"
      ],
      "Resource": [
        "arn:aws:kms:*:111122223333:key/*",
        "arn:aws:kms:*:111122223333:alias/forge-operator/*",
        "arn:aws:kms:*:111122223333:alias/gitea-operator/*"
      ]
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

`hack/aws/operator.tf` creates this role for a test EKS cluster.
