data "google_project" "this" {
  project_id = var.project_id
}

locals {
  role = yamldecode(file("${path.module}/policies/role.yaml"))
  # GKE Workload Identity Federation: the Kubernetes ServiceAccount is the
  # principal, with no Google service account to impersonate.
  principal = "principal://iam.googleapis.com/projects/${data.google_project.this.number}/locations/global/workloadIdentityPools/${var.project_id}.svc.id.goog/subject/ns/${var.namespace}/sa/${var.service_account}"
}

resource "google_project_service" "apis" {
  for_each           = var.enable_services ? toset(["storage.googleapis.com", "cloudkms.googleapis.com", "iam.googleapis.com"]) : toset([])
  project            = var.project_id
  service            = each.value
  disable_on_destroy = false
}

resource "google_project_iam_custom_role" "operator" {
  project     = var.project_id
  role_id     = var.role_id
  title       = local.role.title
  description = local.role.description
  stage       = local.role.stage
  permissions = local.role.includedPermissions
}

resource "google_project_iam_member" "operator" {
  project = var.project_id
  role    = google_project_iam_custom_role.operator.name
  member  = local.principal
}
