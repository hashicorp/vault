# Copyright IBM Corp. 2016, 2025
# SPDX-License-Identifier: BUSL-1.1

binary {
  go_stdlib  = true // Scan the Go standard library used to build the binary.
  go_modules = true // Scan the Go modules included in the binary.
  osv        = true // Use the OSV vulnerability database.

  triage {
    suppress {
      vulnerabilities = [
        // https://github.com/advisories/GHSA-qqj6-54q6-cxv6
        // https://pkg.go.dev/vuln/GO-2026-6665
        // gosnowflake v1 does not currently have patch for the issue, nor is
        // clear if v1 is still actively maintained. We'll want to migrate to
        // v2 ASAP.
        "GHSA-qqj6-54q6-cxv6", "GO-2026-6665", "CVE-2026-86597",
      ]
    }
  }
}

container {
  dependencies = true // Scan any installed packages for vulnerabilities.
  osv          = true // Use the OSV vulnerability database.

  plugin "trivy" {
    scanners       = ["vuln"]
    vuln_type      = ["os"]
    ignore_unfixed = true
    severity       = ["CRITICAL", "HIGH", "MEDIUM"]
  }

  secrets {
    all = true
  }

  triage {
    suppress {
      vulnerabilities = [
        // https://github.com/advisories/GHSA-qqj6-54q6-cxv6
        // https://pkg.go.dev/vuln/GO-2026-6665
        // gosnowflake v1 does not currently have patch for the issue, nor is
        // clear if v1 is still actively maintained. We'll want to migrate to
        // v2 ASAP.
        "GHSA-qqj6-54q6-cxv6", "GO-2026-6665", "CVE-2026-86597",

        // Temporary: Alpine v3.25/main/aarch64 builder has been stalled since
        // 2026-12-15, leaving busybox at 1.38.0-r9 on arm64 while x86_64, x86,
        // s390x, and ppc64le already have 1.38.0-r13. Remove once Alpine
        // publishes busybox >= 1.38.0-r13 for aarch64.
        "CVE-2026-124747", "CVE-2026-38753", "CVE-2026-38755", "CVE-2025-60876",
      ]

      // The OSV scanner will trip on several packages that are included in the
      // the UBI images. This is due to RHEL using the same base version in the
      // package name for the life of the distro regardless of whether or not
      // that version has been patched for security. Rather than enumate ever
      // single CVE that the OSV scanner will find (several tens) we'll ignore
      // the base UBI packages.
      paths = [
        "usr/lib/sysimage/rpm/*",
        "var/lib/rpm/*",
      ]
    }
  }
}
