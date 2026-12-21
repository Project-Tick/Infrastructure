name "foreman-ruby"
default_version "3.3.14"
license "Ruby"
license_file "COPYING"
license_file "BSDL"
license_file "LEGAL"
# Link distribution-provided OpenSSL, libyaml, libffi and zlib so that
# operating-system security updates cover these shared libraries.
source url: "https://cache.ruby-lang.org/pub/ruby/3.3/ruby-#{version}.tar.gz",
       sha256: "d0438ee291b0cacaf97c7a71df4c939d7f3265c8c2d1b8ffe27311f71fc680b0"
relative_path "ruby-#{version}"

build do
  env = with_standard_compiler_flags(with_embedded_path)
  command "./configure --prefix=#{install_dir}/embedded --enable-shared --disable-install-doc --with-openssl-dir=/usr", env: env
  make "-j #{workers}", env: env
  make "install", env: env
end
