container() {
  local id
  id="$(docker ps -q --filter "label=com.docker.compose.project=${PROJECT}" --filter "label=com.docker.compose.service=$1" | head -n 1)"
  [[ -n "${id}" ]] || die "no running $1 container in project ${PROJECT}"
  printf '%s' "${id}"
}

checksum() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$@"
  else
    shasum -a 256 "$@"
  fi
}

verify_and_unpack() {
  local source="$1" target="$2" name
  [[ -f "${source}/manifest" && -f "${source}/SHA256SUMS" ]] || die "${source} is not a complete backup"
  (cd "${source}" && checksum -c SHA256SUMS >/dev/null) || die "checksum mismatch in ${source}"
  for name in postgres.dump postgres.counts mongo.archive mongo.counts objects.tar.gz objects.count; do
    if [[ -f "${source}/${name}.enc" ]]; then
      [[ -n "${PASSPHRASE_FILE}" ]] || die "the backup is encrypted; set BACKUP_PASSPHRASE_FILE"
      openssl enc -d -aes-256-cbc -pbkdf2 -iter 200000 -in "${source}/${name}.enc" -out "${target}/${name}" \
        -pass "file:${PASSPHRASE_FILE}" || die "cannot decrypt ${name}"
    else
      cp "${source}/${name}" "${target}/${name}"
    fi
  done
}
