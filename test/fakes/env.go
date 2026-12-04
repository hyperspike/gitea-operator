/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package fakes holds in-memory fakes of the AWS and Google Cloud APIs the
// object storage clients in internal/client use. They run in-process, so the
// controller's envtest specs and the integration suite can both use them
// without Docker.
package fakes

import (
	"strings"

	"github.com/onsi/ginkgo/v2"
	"google.golang.org/api/option"

	hclient "hyperspike.io/forge-operator/internal/client"
)

// SetAWSEnv points the AWS SDK's default config, which the s3 object client
// loads, at endpoint with static test credentials, for the current spec or
// container.
func SetAWSEnv(endpoint string) {
	ginkgo.GinkgoT().Setenv("AWS_ENDPOINT_URL", endpoint)
	ginkgo.GinkgoT().Setenv("AWS_ACCESS_KEY_ID", "test")
	ginkgo.GinkgoT().Setenv("AWS_SECRET_ACCESS_KEY", "test")
	ginkgo.GinkgoT().Setenv("AWS_CONFIG_FILE", "/dev/null")
	ginkgo.GinkgoT().Setenv("AWS_SHARED_CREDENTIALS_FILE", "/dev/null")
}

// Use points the s3 object client at the fake for the current spec or
// container.
func (f *AWS) Use() { SetAWSEnv(f.URL) }

// Use points the gcs object client at the fake for the current spec or
// container. Cloud Storage and the metadata server are redirected with the
// variables a user of an emulator would set; IAM and Cloud KMS, which have
// none, through hclient.GCPIAMOptions and hclient.GCPKMSOptions.
func (f *GCP) Use() {
	ginkgo.GinkgoT().Setenv("GCE_METADATA_HOST", strings.TrimPrefix(f.URL, "http://"))
	ginkgo.GinkgoT().Setenv("STORAGE_EMULATOR_HOST", f.URL)
	iam, kms := hclient.GCPIAMOptions, hclient.GCPKMSOptions
	redirect := []option.ClientOption{
		option.WithEndpoint(f.URL + "/"),
		option.WithoutAuthentication(),
	}
	hclient.GCPIAMOptions, hclient.GCPKMSOptions = redirect, redirect
	ginkgo.DeferCleanup(func() { hclient.GCPIAMOptions, hclient.GCPKMSOptions = iam, kms })
}
