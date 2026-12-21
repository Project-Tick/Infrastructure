name "foreman"
maintainer "Project Tick"
homepage "https://projecttick.org"
install_dir "/opt/foreman"
build_version "3.0.0"
build_iteration Integer(ENV.fetch("FOREMAN_PACKAGE_ITERATION", "1"))
description "GitLab CI/CD integration and automation platform"
license "LicenseRef-Foreman-3-Pending"
exclude "**/.git"
dependency "preparation"
dependency "foreman"
dependency "version-manifest"
common_packages = %w[systemd ca-certificates util-linux curl]
platform_packages = if File.exist?("/etc/debian_version")
                      ["libssl3 | libssl3t64", "libyaml-0-2", "libffi8", "zlib1g", "libarchive13 | libarchive13t64", "libgmp10", "libcrypt1", "libgcc-s1", "libstdc++6", "passwd"]
                    else
                      %w[openssl-libs libyaml libffi zlib libarchive gmp libxcrypt libgcc libstdc++ shadow-utils]
                    end
(common_packages + platform_packages).each { |package| runtime_dependency package }
