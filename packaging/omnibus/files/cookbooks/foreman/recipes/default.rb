require "yaml"
require "fileutils"

prefix = "/opt/foreman"
config_path = "/etc/foreman/config.yaml"
group "foreman"
user "foreman" do
  gid "foreman"
  system true
  shell "/sbin/nologin"
  home "/var/lib/foreman"
end
directory "/etc/foreman" do
  owner "root"
  group "foreman"
  mode "0750"
end
["/var/lib/foreman", "/var/lib/foreman/artifacts", "/var/lib/foreman/cache"].each do |path|
  directory path do
    owner "foreman"
    group "foreman"
    mode "0700"
    recursive true
  end
end
# A fresh installation gets a private PostgreSQL cluster using peer auth.
# A configured external URL is preserved, including existing installations.
embedded_url = "postgresql:///foreman?host=/var/opt/foreman/postgresql/socket&user=foreman&port=5544"
existing = File.exist?(config_path) ? YAML.safe_load_file(config_path) : {}
db_url = existing.dig("database", "url").to_s
embedded = db_url.empty? || db_url == embedded_url
if embedded
  # The private database runs as a separate operating-system identity.
  group "foreman-postgresql"
  user "foreman-postgresql" do
    gid "foreman-postgresql"
    system true
    shell "/sbin/nologin"
    home "/var/opt/foreman/postgresql"
  end
  directory "/var/opt/foreman" do
    owner "root"
    group "root"
    mode "0755"
    recursive true
  end
  directory "/var/opt/foreman/postgresql" do
    owner "foreman-postgresql"
    group "foreman"
    mode "0750"
  end
  directory "/var/opt/foreman/postgresql/socket" do
    owner "foreman-postgresql"
    group "foreman"
    mode "0770"
  end
  execute "initialize Foreman PostgreSQL" do
    command "#{prefix}/embedded/bin/initdb -D /var/opt/foreman/postgresql/data --auth-local=peer --auth-host=scram-sha-256"
    user "foreman-postgresql"
    not_if { File.exist?("/var/opt/foreman/postgresql/data/PG_VERSION") }
  end
  file "/etc/systemd/system/foreman-postgresql.service" do
    content <<~UNIT
      # Managed by Foreman Omnibus
      [Unit]
      Description=Foreman PostgreSQL
      After=local-fs.target
      [Service]
      User=foreman-postgresql
      Group=foreman-postgresql
      ExecStart=#{prefix}/embedded/bin/postgres -D /var/opt/foreman/postgresql/data -k /var/opt/foreman/postgresql/socket -h '' -p 5544
      Restart=on-failure
      [Install]
      WantedBy=multi-user.target
    UNIT
    mode "0644"
  end
  execute("reload systemd for PostgreSQL") { command "systemctl daemon-reload" }
  service "foreman-postgresql" do
    action [:enable, :start]
  end
  execute "wait for Foreman PostgreSQL" do
    command "#{prefix}/embedded/bin/pg_isready -h /var/opt/foreman/postgresql/socket -p 5544 -d postgres"
    user "foreman-postgresql"
    retries 30
    retry_delay 1
  end
  execute "create Foreman database role" do
    user "foreman-postgresql"
    command "#{prefix}/embedded/bin/createuser -h /var/opt/foreman/postgresql/socket -p 5544 foreman"
    not_if "#{prefix}/embedded/bin/psql -h /var/opt/foreman/postgresql/socket -p 5544 -d postgres -Atc \"SELECT 1 FROM pg_roles WHERE rolname='foreman'\" | grep -qx 1", user: "foreman-postgresql"
  end
  execute "create Foreman database" do
    user "foreman-postgresql"
    command "#{prefix}/embedded/bin/createdb -h /var/opt/foreman/postgresql/socket -p 5544 -O foreman foreman"
    not_if "#{prefix}/embedded/bin/psql -h /var/opt/foreman/postgresql/socket -p 5544 -d postgres -Atc \"SELECT 1 FROM pg_database WHERE datname='foreman'\" | grep -qx 1", user: "foreman-postgresql"
  end
end
if db_url.empty?
  # Preserve locally entered credentials when filling in the database URL.
  config = File.exist?(config_path) ? existing : YAML.safe_load_file("#{prefix}/embedded/config.example.yaml")
  config["database"] ||= {}
  config["database"]["url"] = embedded_url
  file config_path do
    content YAML.dump(config)
    owner "root"
    group "foreman"
    mode "0640"
    sensitive true
  end
end
file config_path do
  owner "root"
  group "foreman"
  mode "0640"
  action :touch
  only_if { File.exist?(config_path) }
end
file "/etc/systemd/system/foreman.service" do
  content lazy {
    unit = File.read("#{prefix}/embedded/systemd/foreman.service").gsub("/usr/bin/foreman", "#{prefix}/bin/foreman")
    unit = unit.gsub(" postgresql.service", "").gsub("Requires=postgresql.service\n", "")
    unit = unit.sub("[Unit]\n", "[Unit]\nRequires=foreman-postgresql.service\nAfter=foreman-postgresql.service\n") if embedded
    "# Managed by Foreman Omnibus\n" + unit
  }
  mode "0644"
end
execute("reload Foreman systemd units") { command "systemctl daemon-reload" }
service "foreman" do
  action [:enable, :restart]
end

file "/etc/systemd/system/foreman-update.service" do
  content lazy { "# Managed by Foreman Omnibus\n" + File.read("#{prefix}/embedded/systemd/foreman-update.service").sub("/usr/libexec/foreman-update", "#{prefix}/embedded/systemd/foreman-update") }
  mode "0644"
end
file "/etc/systemd/system/foreman-update.timer" do
  content lazy { "# Managed by Foreman Omnibus\n" + File.read("#{prefix}/embedded/systemd/foreman-update.timer") }
  mode "0644"
end
execute("reload Foreman updater units") { command "systemctl daemon-reload" }
