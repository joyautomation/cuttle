#!/usr/bin/env bash
# release-publish.sh <release dir> <tag> [--check | --dry-run]: makes the GitHub release
# of a tag from the built files. It refuses wrong sums, a missing archive, a
# tag whose commit isn't in main's history, a commit that ci hasn't passed as a
# push to main and a release that exists already.
# With --check it refuses the same and then publishes nothing: run before
# anything public is said about the files. With --dry-run it asks nothing about
# the tag either, which a dry run doesn't have. It needs gh, GH_TOKEN,
# GITHUB_REPOSITORY and, but for a dry run, GITHUB_SHA.
set -euo pipefail
dir=$(cd "$1" && pwd) tag=$2 mode=${3:-}
die() { echo "release-publish: $*" >&2; exit 1; }
case $mode in "" | --check | --dry-run) ;; *) die "what is $mode?" ;; esac
repo=${GITHUB_REPOSITORY:?}
[[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z][0-9A-Za-z.]*)?$ ]] || [[ $mode = --dry-run && $tag =~ ^dev-[0-9a-f]{12}$ ]] ||
  die "$tag isn't a version such as v1.2.3 or v1.2.3-rc.1"

# Exactly these files, each in SHA256SUMS with its own sum.
want=(
  "cuttle-mcp_${tag}_darwin_amd64.tar.gz"
  "cuttle-mcp_${tag}_darwin_arm64.tar.gz"
  "cuttle-mcp_${tag}_windows_amd64.zip"
  "cuttle_${tag}_linux_amd64.tar.gz"
  "cuttle_${tag}_linux_arm64.tar.gz"
)
expected=$(printf '%s\n' "${want[@]}" SHA256SUMS | LC_ALL=C sort)
present=$(cd "$dir" && find . -mindepth 1 -printf '%P\n' | LC_ALL=C sort)
[ "$present" = "$expected" ] || die "the files aren't those of a release of $tag:"$'\n'"$present"
listed=$(awk '{ print $2 }' "$dir/SHA256SUMS" | LC_ALL=C sort)
[ "$listed" = "$(printf '%s\n' "${want[@]}" | LC_ALL=C sort)" ] || die "SHA256SUMS doesn't list each archive once"
(cd "$dir" && sha256sum --strict -c SHA256SUMS) || die "a sum is wrong"

# The list, not one release by its tag: it has the drafts too.
releases=$(gh api --paginate "repos/$repo/releases" --jq '.[].tag_name') || die "the releases can't be listed"
! grep -qxF -- "$tag" <<<"$releases" || die "a release of $tag exists already, a draft perhaps: it is never overwritten"

if [ "$mode" = --dry-run ]; then
  echo "release-publish: dry run: would publish $tag with:"
  printf '  %s\n' "${want[@]}" SHA256SUMS
  exit 0
fi
sha=${GITHUB_SHA:?}
tagged=$(gh api "repos/$repo/commits/refs/tags/$tag" --jq .sha) || die "there is no tag $tag"
[ "$tagged" = "$sha" ] || die "$tag is at $tagged now, and the files were built from $sha"
# "behind" and "identical": the commit is in main's history.
status=$(gh api "repos/$repo/compare/main...$sha" --jq .status) || die "main can't be compared with $sha"
case $status in
  behind | identical) ;;
  *) die "$tag isn't on main's history ($status): merge it first" ;;
esac
# main's history also has commits that ci found red, or never ran: every job of
# its newest run for a push of this commit to main has to be a success.
run=$(gh api "repos/$repo/actions/workflows/ci.yml/runs?head_sha=$sha&event=push&branch=main&per_page=100" \
  --jq '.workflow_runs | sort_by(.run_number) | last // empty | "\(.id) \(.status)"') || die "ci's runs can't be read"
[ -n "$run" ] || die "ci has no run of a push to main for $sha: if it was only just pushed, rerun this job later"
read -r id state <<<"$run"
[ "$state" = completed ] || die "ci is still running on $sha ($state): rerun this job when it is done"
jobs=$(gh api --paginate "repos/$repo/actions/runs/$id/jobs?filter=latest&per_page=100" \
  --jq '.jobs[] | "\(.conclusion) \(.name)"') || die "the jobs of ci's run $id can't be read"
[ -n "$jobs" ] || die "ci's run $id has no jobs: a newer push to main replaced it, perhaps. Rerun all of it, and this job once it passes"
red=$(grep -v '^success ' <<<"$jobs" || true)
[ -z "$red" ] || die "ci isn't green on $sha. Rerun its failed jobs, or all of them when a newer push cancelled it, and this job once they pass. Not a success:"$'\n'"$red"
if [ "$mode" = --check ]; then
  echo "release-publish: $tag can be published"
  exit 0
fi
pre=()
[[ $tag != *-* ]] || pre=(--prerelease)
notes="Check what you downloaded against SHA256SUMS: \`sha256sum -c --ignore-missing SHA256SUMS\`.
Where it was built: \`gh attestation verify <file> --repo $repo\`."
gh release create "$tag" --repo "$repo" --verify-tag --title "$tag" --notes "$notes" "${pre[@]}" \
  "${want[@]/#/$dir/}" "$dir/SHA256SUMS"
