# Copyright IBM Corp. 2016, 2026
# SPDX-License-Identifier: BUSL-1.1

terraform {
  required_providers {
    enos = {
      source = "registry.terraform.io/hashicorp-forge/enos"
    }
  }
}

variable "hosts" {
  type = map(object({
    private_ip = string
    public_ip  = string
  }))
  description = "The vault cluster instances that were created"
}

variable "license" {
  type        = string
  sensitive   = true
  description = "The contents of the Vault Enterprise license"
}

variable "service_username" {
  type        = string
  description = "The user that the Vault service runs as"
  default     = "vault"
}

// Write the license to disk and point Vault at it with a systemd drop-in. This is used when
// migrating a cluster that was started without a license (CE) so that the Enterprise binary will
// find a license on its next start. A drop-in works for both config_mode "file" and "env".
resource "enos_remote_exec" "vault_apply_ent_license" {
  for_each = var.hosts

  environment = {
    VAULT_LICENSE      = var.license
    VAULT_SERVICE_USER = var.service_username
  }

  scripts = [abspath("${path.module}/scripts/apply-license.sh")]

  transport = {
    ssh = {
      host = each.value.public_ip
    }
  }
}
