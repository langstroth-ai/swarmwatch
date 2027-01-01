#!/usr/bin/env ruby
# frozen_string_literal: true

# Checks swarmwatch's release pipeline (ported from langstroth-ai/ligus-term's
# scripts/test-release-workflow.rb):
#
#   - every job fails fast on a tag that is not v<Chart.yaml version ==
#     appVersion> with a released CHANGELOG.md section;
#   - the archives land on the tag's one DRAFT release and nothing is
#     published until every build, the checksums, the image and the chart
#     succeeded and the draft holds every asset; promotion stays manual;
#   - ci.yml builds every target the release ships, through the same action,
#     and ci-ok needs every CI job (the kind end-to-end test included);
#   - the image and the chart go to ghcr.io with the chart's version;
#   - the formula follows publish, goes through tap-push.sh, skips without the
#     token or while the repo is private, and never prints the tap token (the
#     formula job is run here against stubs and a local tap);
#   - macOS signing uses swarmwatch's identifier and skips cleanly without the
#     secrets, and fails when they are half set;
#   - cut-release.yml checks admin, ci-ok on the exact commit and the version
#     before it pushes the tag, then calls release.yml;
#   - every script a workflow runs is executable in git, and every action is
#     pinned to a commit SHA.
#
#   ruby scripts/test-release-workflow.rb

require "digest"
require "json"
require "minitest/autorun"
require "open3"
require "tmpdir"
require "fileutils"
require "yaml"

ROOT = File.expand_path("..", __dir__)
def load_yaml(path)
  YAML.safe_load(File.read(File.join(ROOT, path)))
end
RELEASE = load_yaml(".github/workflows/release.yml")
CI = load_yaml(".github/workflows/ci.yml")
CUT = load_yaml(".github/workflows/cut-release.yml")
BUILD = load_yaml(".github/actions/build-swarmwatch/action.yml")
ACTION = "./.github/actions/build-swarmwatch"
TARGETS = %w[darwin_arm64 darwin_amd64 linux_amd64 linux_arm64].freeze

def steps(workflow, job)
  workflow.fetch("jobs").fetch(job).fetch("steps")
end

def run_text(workflow, job)
  steps(workflow, job).map { |s| s["run"].to_s }.join("\n")
end

# YAML parses the bare key `on` as true.
def triggers(workflow)
  workflow["on"] || workflow[true]
end

def matrix(workflow, job)
  workflow.fetch("jobs").fetch(job).dig("strategy", "matrix", "include")
end

def matrix_targets(workflow, job)
  matrix(workflow, job).map { |e| "#{e['goos']}_#{e['goarch']}" }
end

def step_named(workflow, job, name)
  s = steps(workflow, job).find { |st| st["name"] == name }
  raise "#{job} has no step #{name}" unless s

  s
end

def index_of(workflow, job, &blk)
  i = steps(workflow, job).index(&blk)
  raise "#{job}: no such step" unless i

  i
end

class Targets < Minitest::Test
  def test_release_ships_the_four_targets
    assert_equal TARGETS.sort, matrix_targets(RELEASE, "build").sort
    matrix(RELEASE, "build").each do |e|
      want = e["goos"] == "darwin" ? "macos-latest" : "ubuntu-latest"
      assert_equal want, e["runner"], "#{e['goos']}_#{e['goarch']} builds on #{e['runner']}"
    end
  end

  def test_ci_builds_every_release_target
    assert_equal matrix_targets(RELEASE, "build").sort, matrix_targets(CI, "targets").sort
  end

  def test_both_build_through_the_shared_action_with_the_built_ui
    [[RELEASE, "build"], [CI, "targets"]].each do |wf, job|
      st = steps(wf, job)
      build = st.index { |s| s["uses"] == ACTION }
      ui = st.index { |s| s["uses"].to_s.start_with?("actions/download-artifact@") }
      refute_nil build, "#{job} does not build through #{ACTION}"
      refute_nil ui, "#{job} does not download the built UI"
      assert_equal "ui-dist", st[ui].dig("with", "name")
      assert_equal "ui/dist", st[ui].dig("with", "path")
      assert_operator ui, :<, build
      assert_equal "${{ matrix.goos }}", st[build].dig("with", "goos")
      assert_equal "${{ matrix.goarch }}", st[build].dig("with", "goarch")
      # Nobody builds swarmwatch beside the action, where it could drift.
      refute_match(/go build|CGO_ENABLED/, run_text(wf, job))
    end
    assert_equal "${{ needs.release.outputs.version }}", step_named(RELEASE, "build", "Build swarmwatch").dig("with", "version")
  end

  def test_the_ui_is_built_once_and_shared
    up = steps(RELEASE, "ui").find { |s| s["uses"].to_s.start_with?("actions/upload-artifact@") }
    assert_equal "ui-dist", up.dig("with", "name")
    assert_equal "error", up.dig("with", "if-no-files-found")
    assert_includes Array(RELEASE.dig("jobs", "build", "needs")), "ui"
    assert_equal ["ui"], Array(CI.dig("jobs", "targets", "needs"))
  end

  def test_shared_action_builds_static_with_the_ui_and_the_version
    st = BUILD.dig("runs", "steps")
    build = st.find { |s| s["id"] == "build" }
    assert_equal "0", build.dig("env", "CGO_ENABLED")
    text = build["run"]
    assert_includes text, '-ldflags "-s -w -X main.version=$VERSION"'
    assert_includes text, "-trimpath"
    assert_includes text, "test -f ui/dist/index.html"
    assert_includes text, %(grep -aq '<div id="root">')
    assert_includes text, "statically linked"
    # The Dockerfile builds the image's binary the same way.
    docker = File.read(File.join(ROOT, "Dockerfile"))
    assert_includes docker, "CGO_ENABLED=0"
    assert_includes docker, '-X main.version=${VERSION}'
  end

  def test_the_sqlite_driver_is_pure_go
    mod = File.read(File.join(ROOT, "go.mod"))
    assert_match(/modernc\.org\/sqlite/, mod)
    refute_match(/mattn\/go-sqlite3/, mod, "a cgo SQLite driver breaks the CGO_ENABLED=0 builds")
  end

  def test_asset_check_and_formula_use_the_same_targets
    script = File.read(File.join(ROOT, "scripts/check-release-assets.py"))
    listed = script[/^TARGETS = \((.*?)\)/m, 1].scan(/"([^"]+)"/).flatten
    assert_equal TARGETS.sort, listed.sort
    gen = File.read(File.join(ROOT, "scripts/gen-formula.sh"))
    assert_equal TARGETS.sort, gen.scan(/^(\w+)=\$\(sha (\w+)\)$/).map { |a, b| assert_equal(a, b) && b }.sort
    TARGETS.each { |t| assert_includes gen, "swarmwatch_${version}_#{t}.tar.gz" }
  end
end

class CiOk < Minitest::Test
  def test_ci_ok_needs_every_other_job
    others = CI.fetch("jobs").keys - ["ci-ok"]
    assert_equal others.sort, Array(CI.dig("jobs", "ci-ok", "needs")).sort
    assert_equal "always()", CI.dig("jobs", "ci-ok", "if")
    gate = CI.dig("jobs", "ci-ok", "steps").find { |s| s["run"] == "exit 1" }
    %w[failure cancelled skipped].each { |r| assert_includes gate["if"], "'#{r}'" }
  end

  def test_the_kind_end_to_end_test_is_under_ci_ok
    assert CI.fetch("jobs").key?("kind-e2e")
    assert_includes run_text(CI, "kind-e2e"), "helm test swarmwatch"
    refute File.exist?(File.join(ROOT, ".github/workflows/kind-e2e.yml")), "kind-e2e runs as a ci.yml job, under ci-ok"
  end

  def test_ci_runs_on_main_pushes_and_prs
    assert_equal ["main"], triggers(CI)["push"]["branches"]
    assert triggers(CI).key?("pull_request")
  end

  def test_ci_runs_the_release_tooling_tests
    text = run_text(CI, "release-tooling")
    assert_includes text, "ruby scripts/test-release-workflow.rb"
    assert_includes text, "bash scripts/test-tap-push.sh"
    assert_includes text, "shellcheck scripts/*.sh"
    assert_match(%r{go run github\.com/rhysd/actionlint/cmd/actionlint@v\d+\.\d+\.\d+}, text)
  end
end

# Every job that builds or pushes refuses a tag whose version isn't the
# chart's, before it builds anything.
class FailFast < Minitest::Test
  def test_every_producing_job_checks_the_tag_first
    %w[build checksums image chart].each do |job|
      st = steps(RELEASE, job)
      check = st.index { |s| s["run"].to_s.include?("scripts/check-release-config.sh") }
      refute_nil check, "#{job} does not check the tag"
      first_work = st.index { |s| !s["uses"].to_s.start_with?("actions/checkout@") && !s["run"].to_s.include?("check-release-config.sh") }
      assert_operator check, :<, first_work, "#{job} works before checking the tag"
    end
  end

  def test_the_release_job_checks_before_the_draft_and_uses_the_notes
    text = run_text(RELEASE, "release")
    assert_operator text.index("scripts/check-release-config.sh"), :<, text.index("scripts/release-notes.sh")
    assert_operator text.index("scripts/release-notes.sh"), :<, text.index("scripts/ensure-release.sh")
    assert_includes text, 'scripts/ensure-release.sh "$GITHUB_REPOSITORY" "$TAG" "$notes"'
    assert_includes text, 'version=${TAG#v}'
  end
end

# The release stays a draft until every job succeeded: one job publishes, it
# waits on everything, and the formula follows it.
class DraftUntilComplete < Minitest::Test
  BUILD_JOBS = %w[release ui build checksums image chart].freeze

  def publish
    RELEASE.fetch("jobs").fetch("publish")
  end

  def test_publish_needs_every_other_job_but_the_formula
    assert_equal BUILD_JOBS.sort, Array(publish["needs"]).sort
    assert_equal (RELEASE["jobs"].keys - %w[publish formula]).sort, BUILD_JOBS.sort
  end

  def test_publish_requires_each_job_to_succeed
    cond = publish["if"].to_s
    BUILD_JOBS.each do |j|
      assert_includes cond, "needs.#{j}.result == 'success'", "publish does not wait for #{j} to succeed"
    end
    assert_includes cond, "!cancelled()"
    refute_match(/always\(\)|failure\(\)/, cond)
  end

  def test_publish_checks_the_draft_then_publishes_a_prerelease_by_id
    st = publish["steps"]
    assets = st.index { |s| s["run"].to_s.include?("scripts/check-release-assets.py") }
    patch = st.index { |s| s["run"].to_s.include?("-X PATCH") }
    refute_nil assets, "publish does not check the draft's assets"
    refute_nil patch, "publish never publishes"
    assert_operator assets, :<, patch
    run = st[patch]["run"]
    assert_includes run, "releases/$RELEASE_ID"
    assert_includes run, "draft=false"
    assert_includes run, "prerelease=true"
    assert_includes run, "make_latest=false", "promotion to Latest stays manual"
    refute_includes run, "--latest"
    assert_operator run.index('"true $TAG"'), :<, run.index("-X PATCH"), "publish must check it holds the tag's draft"
  end

  def test_only_publish_publishes
    RELEASE["jobs"].each do |name, job|
      next if name == "publish"

      text = job.fetch("steps", []).map { |s| s["run"].to_s }.join("\n")
      refute_match(/draft=false|-X PATCH|release edit|--latest|gh release create/, text, "#{name} changes the release's state")
      job.fetch("steps", []).each do |s|
        refute s["uses"].to_s.start_with?("softprops/action-gh-release@"), "#{name} would publish the draft"
      end
    end
  end

  def test_ensure_release_creates_a_draft_prerelease
    script = File.read(File.join(ROOT, "scripts/ensure-release.sh"))
    assert_match(/-F draft=true/, script)
    assert_match(/-F prerelease=true/, script)
    assert_match(/-f body="\$body"/, script)
    refute_match(/gh release create/, script)
  end

  def test_uploads_go_only_into_the_draft
    %w[build checksums].each do |job|
      up = steps(RELEASE, job).find { |s| s["run"].to_s.include?("gh release upload") }
      refute_nil up, "#{job} uploads nothing"
      assert_includes up["run"], '"$RELEASE_ID true"'
      assert_operator up["run"].index('"$RELEASE_ID true"'), :<, up["run"].index("gh release upload")
    end
    assert_includes step_named(RELEASE, "build", "Attach to the draft release")["run"], '--clobber "$ARCHIVE"'
    stage = step_named(RELEASE, "build", "Stage asset")["run"]
    assert_includes stage, 'name="swarmwatch_${VERSION}_${TARGET}.tar.gz"'
    assert_equal "${{ matrix.goos }}_${{ matrix.goarch }}", step_named(RELEASE, "build", "Stage asset").dig("env", "TARGET")
    sums = run_text(RELEASE, "checksums")
    assert_includes sums, "sha256sum -- swarmwatch_*.tar.gz) > SHA256SUMS"
    assert_includes sums, "releases/$RELEASE_ID/assets"
  end

  def test_every_job_builds_the_tag_not_the_branch
    RELEASE["jobs"].each do |name, job|
      job.fetch("steps", []).select { |s| s["uses"].to_s.start_with?("actions/checkout@") }.each do |s|
        assert_includes s.dig("with", "ref").to_s, "refs/tags/", "#{name} checks out something other than the tag"
        assert_equal false, s.dig("with", "persist-credentials"), "#{name} keeps the checkout token"
      end
    end
  end

  def test_one_release_run_per_tag_never_cancelled
    c = RELEASE.fetch("concurrency")
    assert_includes c["group"], "inputs.tag || github.ref_name"
    assert_equal false, c["cancel-in-progress"]
  end

  def test_tag_push_fallback_and_call_triggers
    assert_equal ["v*"], triggers(RELEASE)["push"]["tags"]
    assert triggers(RELEASE)["workflow_call"]["inputs"]["tag"]["required"]
    assert triggers(RELEASE).key?("workflow_dispatch")
  end

  def test_least_privilege
    assert_equal({ "contents" => "write" }, RELEASE["permissions"])
    %w[image chart].each do |j|
      assert_equal({ "contents" => "read", "packages" => "write" }, RELEASE.dig("jobs", j, "permissions"))
    end
  end
end

class ImageAndChart < Minitest::Test
  def values_repository
    YAML.safe_load(File.read(File.join(ROOT, "deploy/helm/swarmwatch/values.yaml"))).dig("image", "repository")
  end

  def test_the_image_is_the_one_the_chart_deploys
    assert_equal "ghcr.io/langstroth-ai/swarmwatch", RELEASE.dig("env", "IMAGE")
    assert_equal RELEASE.dig("env", "IMAGE"), values_repository
  end

  def test_the_image_is_multi_arch_with_only_the_version_tag
    push = steps(RELEASE, "image").find { |s| s["uses"].to_s.start_with?("docker/build-push-action@") }
    w = push["with"]
    assert_equal "linux/amd64,linux/arm64", w["platforms"]
    assert_equal true, w["push"]
    assert_equal "${{ env.IMAGE }}:${{ needs.release.outputs.version }}", w["tags"], "one tag: the version (no :latest)"
    assert_equal "VERSION=${{ needs.release.outputs.version }}", w["build-args"]
    refute_includes JSON.dump(RELEASE), ":latest"
    check = step_named(RELEASE, "image", "Check the pushed image")["run"]
    assert_includes check, '"linux/amd64,linux/arm64"'
    assert_includes check, '"swarmwatch $VERSION"'
  end

  def test_images_and_charts_wait_for_the_binaries
    assert_equal %w[build release], Array(RELEASE.dig("jobs", "image", "needs")).sort
    assert_equal %w[image release], Array(RELEASE.dig("jobs", "chart", "needs")).sort, "the chart points at the image: push it first"
  end

  def test_the_chart_goes_to_the_oci_repo_with_the_tags_version
    assert_equal "oci://ghcr.io/langstroth-ai/charts", RELEASE.dig("env", "CHART_REPO")
    text = run_text(RELEASE, "chart")
    assert_includes text, "deploy/helm/swarmwatch/ci/render-test.sh"
    assert_includes text, 'pkg="$out/swarmwatch-$VERSION.tgz"'
    assert_includes text, '"appVersion: $VERSION"'
    assert_includes text, 'helm push "$pkg" "$CHART_REPO"'
    assert_includes text, "--password-stdin"
  end
end

class Formula < Minitest::Test
  def job
    RELEASE.fetch("jobs").fetch("formula")
  end

  def test_formula_runs_after_publish
    assert_equal ["publish"], Array(job["needs"])
    assert_includes job["if"].to_s, "needs.publish.result == 'success'"
    assert_includes job["if"].to_s, "!cancelled()"
  end

  def test_formula_goes_through_gen_formula_and_tap_push
    text = run_text(RELEASE, "formula")
    assert_includes text, "scripts/gen-formula.sh"
    assert_includes text, "scripts/tap-push.sh tap"
    assert_includes text, "Formula/swarmwatch.rb"
    assert_includes text, "langstroth-ai/homebrew-ligus.git"
    refute_match(/git push/, text, "only tap-push.sh pushes to the tap")
  end

  def test_formula_skips_without_the_token_or_while_private
    text = run_text(RELEASE, "formula")
    assert_operator text.index('if [ -z "${TAP_TOKEN:-}" ]'), :<, text.index("git clone")
    assert_operator text.index('if [ "$private" != false ]'), :<, text.index("git clone")
    assert_equal "${{ secrets.HOMEBREW_TAP_TOKEN }}", job["steps"].last.dig("env", "TAP_TOKEN")
  end

  def test_no_token_echo
    text = run_text(RELEASE, "formula")
    refute_match(/set -x|set -o xtrace|bash -x/, text)
    text.lines.grep(/TAP_TOKEN/).each do |l|
      refute_match(/echo|printf|cat /, l.sub(/echo "HOMEBREW_TAP_TOKEN not set[^"]*"/, ""), "prints the token: #{l}")
    end
    push = File.read(File.join(ROOT, "scripts/tap-push.sh"))
    refute_match(/set -x|remote get-url|remote -v/, push)
  end

  # Runs the formula step itself, with gh and the tap's git remote stubbed.
  def run_job(private_repo:, token: "ghp_SECRET_TOKEN_must_not_print_1234")
    run = job["steps"].last["run"]
    Dir.mktmpdir do |dir|
      env = { "GIT_CONFIG_GLOBAL" => "/dev/null", "GIT_CONFIG_NOSYSTEM" => "1" }
      tap = File.join(dir, "tap.git")
      seed = File.join(dir, "seed")
      sh = lambda do |*cmd|
        out, st = Open3.capture2e(env, *cmd)
        assert st.success?, "#{cmd.join(' ')}: #{out}"
      end
      sh.call("git", "init", "-q", "--bare", "-b", "main", tap)
      sh.call("git", "init", "-q", "-b", "main", seed)
      FileUtils.mkdir_p(File.join(seed, "Formula"))
      File.write(File.join(seed, "Formula/ligus.rb"), "class Ligus < Formula\nend\n")
      sh.call("git", "-C", seed, "add", "-A")
      sh.call("git", "-C", seed, "-c", "user.name=s", "-c", "user.email=s@example.com", "commit", "-q", "-m", "seed")
      sh.call("git", "-C", seed, "push", "-q", tap, "main")

      sums = TARGETS.map { |t| "#{Digest::SHA256.hexdigest(t)}  swarmwatch_0.1.0_#{t}.tar.gz\n" }.join
      File.write(File.join(dir, "fixture-sums"), sums)
      stubs = File.join(dir, "bin")
      FileUtils.mkdir_p(stubs)
      real_git = `sh -c 'command -v git'`.strip
      # gh api repos/R --jq .private, and gh release download ... --output O
      File.write(File.join(stubs, "gh"), <<~SH)
        #!/bin/sh
        if [ "$1" = api ]; then echo #{private_repo}; exit 0; fi
        out=""
        while [ $# -gt 0 ]; do
          case "$1" in --output) out=$2; shift ;; esac
          shift
        done
        cp "#{dir}/fixture-sums" "$out"
      SH
      # git clone <token url> tap -> clone the local tap instead.
      File.write(File.join(stubs, "git"), <<~SH)
        #!/bin/sh
        if [ "$1" = clone ]; then
          for a in "$@"; do last=$a; done
          exec #{real_git} clone -q "#{tap}" "$last"
        fi
        exec #{real_git} "$@"
      SH
      File.chmod(0o755, File.join(stubs, "gh"), File.join(stubs, "git"))
      work = File.join(dir, "work")
      FileUtils.mkdir_p(work)
      FileUtils.ln_s(File.join(ROOT, "scripts"), File.join(work, "scripts"))
      script = File.join(dir, "formula.sh")
      File.write(script, run)
      run_env = env.merge(
        "PATH" => "#{stubs}:#{ENV['PATH']}", "TAP_TOKEN" => token, "GH_TOKEN" => "x",
        "TAG" => "v0.1.0", "GITHUB_REPOSITORY" => "langstroth-ai/swarmwatch", "RUNNER_TEMP" => dir
      )
      out, st = Open3.capture2e(run_env, "bash", script, chdir: work)
      formula = `git --git-dir=#{tap} show main:Formula/swarmwatch.rb 2>/dev/null`
      yield out, st, formula, tap, sums
    end
  end

  def test_the_job_writes_a_working_formula_and_never_prints_the_token
    token = "ghp_SECRET_TOKEN_must_not_print_1234"
    run_job(private_repo: false, token: token) do |out, st, formula, tap, sums|
      assert st.success?, out
      refute_includes out, token, "the formula job printed the tap token"
      assert_includes out, "Pushed 'swarmwatch 0.1.0' to the tap"
      assert_match(/\Aclass Swarmwatch < Formula\n/, formula, "the formula must start flush, not YAML-indented")
      assert_includes formula, 'version "0.1.0"'
      sums.lines.each do |l|
        hash, name = l.split
        assert_includes formula, %(url "https://github.com/langstroth-ai/swarmwatch/releases/download/v0.1.0/#{name}")
        assert_includes formula, %(sha256 "#{hash}")
      end
      assert_includes formula, 'bin.install "swarmwatch"'
      assert_includes formula, 'shell_output("#{bin}/swarmwatch version")'
      refute_includes formula, token
      _o, rc = Open3.capture2e("ruby", "-c", "-e", formula.gsub(/^class Swarmwatch < Formula/, "class Formula; end\nclass Swarmwatch < Formula"))
      assert rc.success?, "the formula is not valid Ruby"
      assert_equal "class Ligus < Formula\nend\n", `git --git-dir=#{tap} show main:Formula/ligus.rb`,
                   "the other formula on the tap is untouched"
      assert_equal "github-actions[bot]", `git --git-dir=#{tap} log -1 --format=%an main`.strip
    end
  end

  def test_the_job_pushes_nothing_while_the_repo_is_private
    run_job(private_repo: true) do |out, st, formula, _tap, _sums|
      assert st.success?, out
      assert_includes out, "private"
      assert_equal "", formula
    end
  end

  def test_the_job_pushes_nothing_without_the_token
    run_job(private_repo: false, token: "") do |out, st, formula, _tap, _sums|
      assert st.success?, out
      assert_includes out, "HOMEBREW_TAP_TOKEN not set"
      assert_equal "", formula
    end
  end
end

class MacosSigning < Minitest::Test
  SIGN = File.join(ROOT, "scripts/macos-sign.sh")

  def test_signing_uses_swarmwatchs_identifier
    src = File.read(SIGN)
    assert_includes src, %(IDENTIFIER="ai.langstroth.swarmwatch")
    assert_includes src, '--identifier "$IDENTIFIER"'
    assert_includes src, "--options runtime"
    assert_includes src, "--timestamp"
    assert_includes src, "xcrun notarytool submit"
    assert_includes src, "ditto -c -k --keepParent", "a bare binary is notarized as a zip"
  end

  def test_configure_runs_before_the_build_and_signing_after
    st = steps(RELEASE, "build")
    configure = st.index { |s| s["run"].to_s.include?("macos-sign.sh configure") }
    build = st.index { |s| s["uses"] == ACTION }
    sign = st.index { |s| s["run"].to_s.include?("macos-sign.sh sign") }
    notarize = st.index { |s| s["run"].to_s.include?("macos-sign.sh notarize") }
    stage = st.index { |s| s["name"] == "Stage asset" }
    assert_operator configure, :<, build
    assert_operator build, :<, sign
    assert_operator sign, :<, notarize
    assert_operator notarize, :<, stage, "the archive must hold the signed binary"
    [sign, notarize].each { |i| assert_includes st[i]["if"], "env.SW_MACOS_SIGNED == '1'" }
    cleanup = st.find { |s| s["run"].to_s.include?("macos-sign.sh cleanup") }
    assert_includes cleanup["if"], "always()"
  end

  def test_skips_cleanly_without_the_certificate
    Dir.mktmpdir do |dir|
      genv = File.join(dir, "env")
      File.write(genv, "")
      out, st = Open3.capture2e({ "APPLE_CERTIFICATE" => "", "GITHUB_ENV" => genv, "RUNNER_TEMP" => dir }, "bash", SIGN, "configure")
      assert st.success?, out
      assert_includes out, "unsigned"
      assert_equal "", File.read(genv), "an unsigned build must not be marked signed"
    end
  end

  def test_a_half_configured_release_fails
    Dir.mktmpdir do |dir|
      genv = File.join(dir, "env")
      File.write(genv, "")
      out, st = Open3.capture2e({ "APPLE_CERTIFICATE" => "x", "APPLE_TEAM_ID" => "", "GITHUB_ENV" => genv, "RUNNER_TEMP" => dir },
                                "bash", SIGN, "configure")
      refute st.success?
      assert_includes out, "APPLE_TEAM_ID"
      assert_equal "", File.read(genv)
    end
  end

  def test_secrets_reach_only_the_macos_signing_steps
    steps(RELEASE, "build").each do |s|
      next unless JSON.dump(s.fetch("env", {})).include?("secrets.APPLE_")

      assert_includes s["if"].to_s, "runner.os == 'macOS'", "#{s['name']} gets Apple secrets on Linux"
      assert_match(/macos-sign\.sh/, s["run"].to_s)
    end
  end
end

# scripts/check-release-config.sh and scripts/release-notes.sh on fixture trees.
class ReleaseConfig < Minitest::Test
  SCRIPT = File.join(ROOT, "scripts/check-release-config.sh")
  NOTES = File.join(ROOT, "scripts/release-notes.sh")

  def tree(version: "0.1.0", app: "0.1.0", heading: "## v0.1.0 (2026-11-21)", body: "- a thing\n")
    Dir.mktmpdir do |dir|
      FileUtils.mkdir_p(File.join(dir, "deploy/helm/swarmwatch"))
      File.write(File.join(dir, "deploy/helm/swarmwatch/Chart.yaml"),
                 %(apiVersion: v2\nname: swarmwatch\n# version and appVersion move together\nversion: #{version}\nappVersion: "#{app}"\n))
      File.write(File.join(dir, "CHANGELOG.md"),
                 "# Changelog\n\nintro\n\n#{heading}\n\n#{body}\n## v0.0.9\n\n- older\n")
      yield dir
    end
  end

  def run_check(tag, env: {}, **kw)
    tree(**kw) do |dir|
      out, st = Open3.capture2e({ "SW_RELEASE_ROOT" => dir }.merge(env), "bash", SCRIPT, tag)
      return [st.success?, out]
    end
  end

  def test_matching_versions_pass
    ok, out = run_check("v0.1.0")
    assert ok, out
    ok, out = run_check("v0.1.0", heading: "## v0.1.0")
    assert ok, out
  end

  def test_chart_mismatches_fail
    ok, out = run_check("v0.1.0", version: "0.0.9")
    refute ok
    assert_includes out, "Chart.yaml has version"
    ok, out = run_check("v0.1.0", app: "0.0.9")
    refute ok
    assert_includes out, "appVersion"
  end

  def test_unreleased_fails_unless_allowed
    ok, out = run_check("v0.1.0", heading: "## v0.1.0 (unreleased)")
    refute ok
    assert_includes out, "(unreleased)"
    ok, out = run_check("v0.1.0", heading: "## v0.1.0 (unreleased)", env: { "SW_ALLOW_UNRELEASED" => "1" })
    assert ok, out
  end

  def test_missing_or_empty_changelog_section_fails
    ok, out = run_check("v0.1.0", heading: "## v0.1.0-rc.1")
    refute ok
    assert_includes out, "no '## v0.1.0' section"
    ok, out = run_check("v0.1.0", body: "")
    refute ok
    assert_includes out, "no notes"
  end

  def test_malformed_tags_fail
    %w[0.1.0 v0.1 v0.1.0/x latest].each do |t|
      ok, = run_check(t)
      refute ok, t
    end
  end

  def test_release_notes_are_the_section_body
    tree(body: "### Added\n\n- a thing\n\n") do |dir|
      out, st = Open3.capture2({ "SW_RELEASE_ROOT" => dir }, "bash", NOTES, "v0.1.0")
      assert st.success?
      assert_equal "### Added\n\n- a thing\n", out
    end
  end

  # main may carry the next version still "(unreleased)"; everything else
  # must already agree.
  def test_the_repo_itself_is_consistent
    chart = YAML.safe_load(File.read(File.join(ROOT, "deploy/helm/swarmwatch/Chart.yaml")))
    out, st = Open3.capture2e({ "SW_ALLOW_UNRELEASED" => "1" }, "bash", SCRIPT, "v#{chart['version']}")
    assert st.success?, out
  end
end

# scripts/check-release-assets.py on fixture drafts.
class CheckReleaseAssets < Minitest::Test
  SCRIPT = File.join(ROOT, "scripts/check-release-assets.py")
  HASH = "a" * 64

  def draft
    assets = TARGETS.map { |t| { "name" => "swarmwatch_0.1.0_#{t}.tar.gz", "state" => "uploaded", "digest" => "sha256:#{HASH}" } }
    assets << { "name" => "SHA256SUMS", "state" => "uploaded" }
    sums = TARGETS.map { |t| "#{HASH}  swarmwatch_0.1.0_#{t}.tar.gz\n" }.join
    [assets, sums]
  end

  def check(assets, sums)
    Dir.mktmpdir do |dir|
      File.write(File.join(dir, "assets.json"), JSON.dump(assets))
      File.write(File.join(dir, "SHA256SUMS"), sums) if sums
      out, _err, status = Open3.capture3("python3", "-I", SCRIPT, "--from-dir", dir, "--tag", "v0.1.0")
      [status.success?, out]
    end
  end

  def test_complete_draft_passes
    ok, out = check(*draft)
    assert ok, out
  end

  def test_missing_archive_fails
    assets, sums = draft
    assets.reject! { |a| a["name"] == "swarmwatch_0.1.0_linux_arm64.tar.gz" }
    ok, out = check(assets, sums)
    refute ok
    assert_includes out, "swarmwatch_0.1.0_linux_arm64.tar.gz: missing"
  end

  def test_missing_sums_fails
    assets, = draft
    assets.reject! { |a| a["name"] == "SHA256SUMS" }
    ok, out = check(assets, nil)
    refute ok
    assert_includes out, "SHA256SUMS: missing"
  end

  def test_sums_without_an_archive_line_fails
    assets, sums = draft
    ok, out = check(assets, sums.lines.reject { |l| l.include?("darwin_amd64") }.join)
    refute ok
    assert_includes out, "has no line for swarmwatch_0.1.0_darwin_amd64.tar.gz"
  end

  def test_sum_that_does_not_match_the_digest_fails
    assets, sums = draft
    ok, out = check(assets, sums.sub("#{HASH}  swarmwatch_0.1.0_linux_amd64", "#{'b' * 64}  swarmwatch_0.1.0_linux_amd64"))
    refute ok
    assert_includes out, "differs"
  end

  def test_stray_assets_and_lines_fail
    assets, sums = draft
    assets << { "name" => "swarmwatch_0.0.9_linux_amd64.tar.gz", "state" => "uploaded" }
    ok, out = check(assets, sums + "#{HASH}  swarmwatch_0.0.9_linux_amd64.tar.gz\n")
    refute ok
    assert_includes out, "not an asset of v0.1.0"
    assert_includes out, "not an archive of v0.1.0"
  end

  def test_unfinished_upload_fails
    assets, sums = draft
    assets.first["state"] = "starter"
    ok, out = check(assets, sums)
    refute ok
    assert_includes out, "upload not finished"
  end
end

# cut-release.yml: the normal way to release, from GitHub, never a laptop.
class CutRelease < Minitest::Test
  def cut_steps
    steps(CUT, "cut")
  end

  def idx(text)
    i = cut_steps.index { |s| s["run"].to_s.include?(text) || s["uses"].to_s.include?(text) }
    refute_nil i, "cut-release has no step with #{text}"
    i
  end

  def test_dispatch_only_with_a_version
    assert_equal ["workflow_dispatch"], triggers(CUT).keys
    inputs = triggers(CUT)["workflow_dispatch"]["inputs"]
    assert inputs["version"]["required"]
    refute inputs["ref"]["required"]
  end

  def test_least_privilege
    assert_equal({}, CUT["permissions"], "nothing by default")
    assert_equal({ "contents" => "write", "checks" => "read" }, CUT.dig("jobs", "cut", "permissions"))
    assert_equal({ "contents" => "write", "packages" => "write" }, CUT.dig("jobs", "release", "permissions"))
  end

  def test_order_of_checks_before_the_tag
    admin = idx("collaborators/$who/permission")
    sha = idx("repos/$GITHUB_REPOSITORY/commits/$ref")
    ci = idx("check_name=ci-ok")
    config = idx("check-release-config.sh")
    tag = idx("git tag -a")
    assert_operator admin, :<, sha
    assert_operator sha, :<, ci
    assert_operator ci, :<, config
    assert_operator config, :<, tag
    refute_includes cut_steps[config].fetch("env", {}).keys, "SW_ALLOW_UNRELEASED"
    tag_run = cut_steps[tag]["run"]
    assert_operator tag_run.index("git ls-remote --tags"), :<, tag_run.index("git tag -a"), "refuse an existing tag first"
    refute_match(/push.*(-f|--force)/, tag_run)
  end

  def test_admins_only_including_reruns
    run = cut_steps[idx("collaborators/$who/permission")]
    assert_includes run["run"], '[ "$perm" != admin ]'
    assert_equal "${{ github.actor }}", run.dig("env", "ACTOR")
    assert_equal "${{ github.triggering_actor }}", run.dig("env", "TRIGGERING_ACTOR")
  end

  def test_ci_ok_must_have_passed_on_that_exact_commit
    st = cut_steps[idx("check_name=ci-ok")]
    assert_equal "${{ steps.sha.outputs.sha }}", st.dig("env", "SHA")
    assert_includes st["run"], "commits/$SHA/check-runs"
    assert_includes st["run"], '.conclusion == "success"'
    assert_includes st["run"], '.app.slug == "github-actions"'
    checkout = cut_steps[idx("actions/checkout@")]
    assert_equal "${{ steps.sha.outputs.sha }}", checkout.dig("with", "ref"), "the checks and the tag must be on one commit"
    assert_includes cut_steps[idx("git tag -a")]["run"], '"$SHA"'
    assert CI.fetch("jobs").key?("ci-ok"), "cut-release waits for a ci-ok job that ci.yml doesn't have"
  end

  def test_pipeline_is_called_once_with_the_tag
    rel = CUT.dig("jobs", "release")
    assert_equal "./.github/workflows/release.yml", rel["uses"]
    assert_equal "${{ needs.cut.outputs.tag }}", rel.dig("with", "tag")
    assert_equal ["cut"], Array(rel["needs"])
    assert_equal "inherit", rel["secrets"]
    checkout = cut_steps[idx("actions/checkout@")]
    refute checkout.fetch("with", {}).key?("token"), "a PAT/App token would make the tag push start release.yml too"
    refute_includes JSON.dump(CUT), "secrets.HOMEBREW", "cut-release itself needs no other secrets"
  end
end

# A script a workflow runs as `scripts/x.sh` must be executable in git, or the
# runner stops with "Permission denied" (ligus-term's first v0.1.1 cut did).
class ScriptsAreExecutable < Minitest::Test
  def test_every_script_a_workflow_runs_directly_is_executable_in_git
    yml = Dir[File.join(ROOT, ".github/{workflows,actions}/**/*.yml")].map { |f| File.read(f) }.join("\n")
    # Commands only: `run: scripts/x.sh …`, a run-block line starting with it
    # or one assigning its output (not `bash scripts/…` or `python3 scripts/…`).
    run = yml.scan(%r{^\s*(?:run:\s*|\w+=\$\()?((?:scripts|deploy/helm/swarmwatch/ci)/[\w.-]+\.(?:sh|py|rb))\b}).flatten.uniq
    assert_includes run, "scripts/check-release-config.sh"
    assert_includes run, "scripts/ensure-release.sh"
    assert_includes run, "scripts/gen-formula.sh"
    modes = Open3.capture2("git", "-C", ROOT, "ls-files", "-s", *run).first
    run.each do |s|
      mode = modes.lines.find { |l| l.split("\t").last.strip == s }&.split&.first
      assert_equal "100755", mode, "#{s} is run directly by a workflow but isn't executable in git (git update-index --chmod=+x #{s})"
    end
  end

  def test_every_script_is_executable_in_git
    modes = Open3.capture2("git", "-C", ROOT, "ls-files", "-s", "scripts").first
    refute_empty modes.lines
    modes.lines.each do |l|
      assert_equal "100755", l.split.first, "#{l.split("\t").last.strip} isn't executable in git"
    end
  end
end

# The decoded certificate lands in an extensionless temp file, so `security
# import` must be told it's PKCS#12 ("Unknown format in import" otherwise;
# ligus-term's second v0.1.1 cut failed on it).
class CertificateImport < Minitest::Test
  def test_the_certificate_is_imported_as_pkcs12
    sign = File.read(File.join(ROOT, "scripts/macos-sign.sh"))
    imports = sign.lines.grep(/^\s*security import/)
    refute_empty imports
    imports.each { |l| assert_match(/-f pkcs12/, l, "security import needs -f pkcs12: #{l.strip}") }
  end
end

# Every third-party action is pinned to a full commit SHA with its tag as a
# comment; local actions are the only unpinned uses.
class PinnedActions < Minitest::Test
  def test_every_action_is_pinned_by_sha
    files = Dir[File.join(ROOT, ".github/{workflows,actions}/**/*.yml")]
    refute_empty files
    files.each do |f|
      File.readlines(f).grep(/^\s*(-\s+)?uses:/).each do |l|
        ref = l[/uses:\s*(\S+)/, 1]
        next if ref.start_with?("./")

        assert_match(%r{\A[\w.-]+/[\w./-]+@[0-9a-f]{40}\z}, ref, "#{File.basename(f)}: #{l.strip} is not pinned by SHA")
        assert_match(/#\s*v\d/, l, "#{File.basename(f)}: #{l.strip} has no version comment")
      end
    end
  end

  def test_one_sha_per_action
    seen = {}
    Dir[File.join(ROOT, ".github/{workflows,actions}/**/*.yml")].each do |f|
      File.read(f).scan(%r{uses:\s*([\w.-]+/[\w./-]+)@([0-9a-f]{40})}).each do |name, sha|
        assert_equal(seen[name], sha, "#{name} is pinned to two SHAs") if seen[name]
        seen[name] = sha
      end
    end
  end
end
