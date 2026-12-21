name "foreman-postgresql"
default_version "17.12"
license "PostgreSQL"
license_file "COPYRIGHT"
source url: "https://ftp.postgresql.org/pub/source/v#{version}/postgresql-#{version}.tar.bz2",
       sha256: "9cf136a703d8ee2f83465c43be4e9e8e7930c82b0bfba13be7e2537be769ac55"
relative_path "postgresql-#{version}"

build do
  env = with_standard_compiler_flags(with_embedded_path)
  command "./configure --prefix=#{install_dir}/embedded --with-openssl --without-icu --without-readline", env: env
  make "-j #{workers}", env: env
  make "install", env: env
end
