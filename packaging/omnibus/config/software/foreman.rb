name "foreman"
default_version "3.0.0"
skip_transitive_dependency_licensing true
dependency "foreman-ruby"
dependency "foreman-postgresql"

build do
  env = with_standard_compiler_flags(with_embedded_path)
  command "curl -fsSL https://packagecloud.io/cinc-project/stable/gems/chef-18.3.0.gem -o chef.gem", env: env
  command "curl -fsSL https://packagecloud.io/cinc-project/stable/gems/chef-bin-18.3.0.gem -o chef-bin.gem", env: env
  command "echo 'ef1ed56a52ad4c9008225906329e75da7ab03ccde8ad0671053ab5e11df849fa  chef.gem' | sha256sum -c -", env: env
  command "echo '062be04cae6fc2b141374375ec5367ddd77bf88f6514962047af9b0a7a632e91  chef-bin.gem' | sha256sum -c -", env: env
  gem "install ./chef.gem ./chef-bin.gem --clear-sources --source https://packagecloud.io/cinc-project/stable --source https://rubygems.org --no-document", env: env
  gem "install omnibus-ctl --version 0.6.10 --no-document", env: env
  block "Install Foreman application and management files" do
    require "fileutils"
    root = File.expand_path("../..", Omnibus::Config.project_root)
    FileUtils.mkdir_p("#{install_dir}/bin")
    FileUtils.install(ENV.fetch("FOREMAN_BINARY"), "#{install_dir}/bin/foreman", mode: 0755)
    FileUtils.install("#{Omnibus::Config.project_root}/files/foreman-ctl", "#{install_dir}/bin/foreman-ctl", mode: 0755)
    FileUtils.cp_r("#{Omnibus::Config.project_root}/files/cookbooks", "#{install_dir}/embedded")
    FileUtils.cp("#{root}/config.example.yaml", "#{install_dir}/embedded/config.example.yaml")
    FileUtils.cp_r(ENV.fetch("FOREMAN_LICENSE_BUNDLE"), "#{install_dir}/licenses")
    FileUtils.cp_r("#{root}/packaging/systemd", "#{install_dir}/embedded/systemd")
    FileUtils.cp("#{root}/packaging/Caddyfile", "#{install_dir}/embedded/Caddyfile")
  end
end
