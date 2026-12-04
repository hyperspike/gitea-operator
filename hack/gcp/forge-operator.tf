# The operator's least-privilege custom role, bound to its ServiceAccount
# through GKE Workload Identity Federation, from the module users install it
# with.
module "forge_operator" {
	source = "../../terraform/gcp"

	project_id = data.google_project.self.project_id
}
