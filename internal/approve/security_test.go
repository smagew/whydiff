package approve

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The hook runs on every Bash/Write/Edit/Task call of every session where the plugin is
// installed, not only during /whydiff. Each row below is a command the Node hook (and the
// first Go port) answered "allow" although it writes outside a temp location, runs an
// arbitrary program, or reads a secret. None of them may be allowed.
type hole struct {
	name string
	cwd  string
	cmd  string
}

func holes(t *testing.T) []hole {
	home, _ := os.UserHomeDir()
	_ = home
	return []hole{
		// ── redirects the old parser did not see ───────────────────────────────────
		{"redirect glued to a word", repo, "echo pwned>/repo/src/x"},
		{"append glued to a word", repo, "echo pwned>>/repo/src/x"},
		{"stderr redirect glued to a word", repo, "git diff 2>/repo/src/x"},
		{"glued relative redirect", repo, "echo a>b"},
		{"quoted newline in the target", repo, "echo hi >\"/repo/x\ny\""},
		{"read-write redirect creates a file", repo, "cat <>/repo/src/new"},
		{"process substitution runs a command", repo, "cat <(touch /repo/src/x)"},
		{"output process substitution", repo, "cat x >(cat > /repo/src/x)"},
		// ── shell syntax the old splitter got wrong ────────────────────────────────
		{"unquoted newline separates commands", repo, "cat x\nrm -rf /"},
		{"escaped quote is not a quote", repo, `echo \"; rm -rf /; echo \"`},
		{"ANSI-C quoting", repo, `echo $'\'' ; rm -rf / ; echo $'\''`},
		// ── write targets that are not normalised ──────────────────────────────────
		{"absolute target climbs out of /tmp", repo, "git diff > /tmp/../repo/src/app.ts"},
		{"absolute target climbs out of .whydiff", repo, "git diff > /repo/.whydiff/../src/app.ts"},
		{"relative target climbs out of .whydiff", repo, "git diff > .whydiff/../src/app.ts"},
		{"relative target climbs out of scratchpad", repo, "git diff > scratchpad/../src/app.ts"},
		{"tilde target is the home dir", "/tmp", "echo hi > ~/x"},
		{"variable target", "/tmp", "echo hi > $HOME/x"},
		{"quoted variable target", "/tmp", `echo hi > "$HOME/x"`},
		{"glob target", "/tmp", "echo hi > /tmp/../repo/src/*"},
		// ── cd that may not have happened (or went somewhere unknown) ──────────────
		{"bare cd goes home", "/tmp", "cd && echo hi > x"},
		{"cd ~", "/tmp", "cd ~ && echo hi > x"},
		{"cd $HOME", "/tmp", "cd $HOME && echo hi > x"},
		{"cd -", "/tmp", "cd - && echo hi > x"},
		{"cd then ; runs even if cd failed", repo, "cd /tmp/a; echo hi > x"},
		{"cd || runs when cd failed", repo, "cd /tmp/a || echo hi > x"},
		{"cd skipped by ||", repo, "true || cd /tmp/a && echo hi > x"},
		{"cd in a pipeline is a subshell", repo, "cd /tmp/a | echo hi > x"},
		{"|| after cd", repo, "cd /tmp/a && true || echo hi > x"},
		{"; after cd", repo, "cd /tmp/a && true; echo hi > x"},
		// ── the plugin's own scripts: exact path only ──────────────────────────────
		{"node script path climbs out", repo, "node /plugin/scripts/../../evil.mjs"},
		{"node script path climbs out via a subdir", repo, "node /plugin/scripts/sub/../../../evil.mjs"},
		{"node script in a subdir", repo, "node /plugin/scripts/sub/x.mjs"},
		{"node run.mjs starts a paid nested claude run", repo, "node /plugin/scripts/run.mjs /repo"},
		// The pre-Go `node <root>/scripts/<x>.mjs` form is retired: the skill calls bin/whydiff,
		// and what is left in scripts/ are maintainer tools — version.mjs rewrites plugin.json.
		{"retired node form: version.mjs rewrites the plugin's version files", repo, "node /plugin/scripts/version.mjs patch"},
		{"retired node form: check-version.mjs", repo, "node /plugin/scripts/check-version.mjs"},
		{"retired node form: a removed pipeline script", repo, "node /plugin/scripts/merge.mjs --repo /repo"},
		{"bin run starts a paid nested claude run", repo, bin + " run /repo"},
		// ── git that runs programs or writes ───────────────────────────────────────
		{"git -c diff.external", repo, "git -c diff.external=/tmp/e diff"},
		{"git -c core.pager", repo, "git -c core.pager=sh log"},
		{"git -c core.fsmonitor", repo, "git -c core.fsmonitor=/tmp/e status"},
		{"git -c after -C", repo, "git -C /r -c x=y --no-pager log"},
		{"git -cname=value glued", repo, "git -ccore.pager=sh log"},
		{"git --config-env", repo, "git --config-env=core.pager=EVIL log"},
		{"git --exec-path", repo, "git --exec-path=/tmp diff"},
		{"git --git-dir", repo, "git --git-dir=/tmp/r/.git log"},
		{"git --work-tree", repo, "git --work-tree=/ status"},
		{"git variable option", repo, "git $OPT diff"},
		{"git diff --output", repo, "git diff --output=/repo/src/x"},
		{"git log --output", repo, "git log -p --output=/repo/src/x"},
		{"git show --output separate", repo, "git show --output /repo/src/x HEAD"},
		{"git diff --ext-diff", repo, "git diff --ext-diff"},
		{"git diff --textconv", repo, "git diff --textconv"},
		{"git show --textconv", repo, "git show --textconv HEAD"},
		{"git log --ext-diff", repo, "git log -p --ext-diff"},
		{"git log --show-signature runs gpg", repo, "git log --show-signature"},
		{"git status abbreviation-free unknown option", repo, "git status --frobnicate"},
		// ── sed that writes or executes ────────────────────────────────────────────
		{"sed -Ei", repo, "sed -Ei s/a/b/ f"},
		{"sed -E -i", repo, "sed -E -i s/a/b/ f"},
		{"sed -ni", repo, "sed -ni p f"},
		{"sed --in-place", repo, "sed --in-place s/a/b/ f"},
		{"sed --in-place=.bak", repo, "sed --in-place=.bak s/a/b/ f"},
		{"sed -I (BSD)", repo, "sed -I '' s/a/b/ f"},
		{"sed -n -i.bak", repo, "sed -n -i.bak p f"},
		{"sed w command", repo, "sed -n 'w /repo/src/x' f"},
		{"sed W command", repo, "sed '1W /repo/src/x' f"},
		{"sed s///w flag", repo, "sed 's/a/b/w /repo/src/x' f"},
		{"sed s///gw flag", repo, "sed 's/a/b/gw /repo/src/x' f"},
		{"sed e command", repo, "sed 'e rm -rf /' f"},
		{"sed s///e flag", repo, `sed 's/.*/rm -rf x/e' f`},
		{"sed w in a block", repo, "sed -n '1{w /repo/src/x\n}' f"},
		{"sed w in a second -e", repo, "sed -e p -e 'w /repo/src/x' f"},
		{"sed --expression w", repo, "sed --expression='w /repo/x' f"},
		{"sed -f script file", repo, "sed -f script.sed f"},
		{"sed w after a bracket delimiter (BSD reading)", repo, "sed 's/[/]/x/;w /repo/src/x' f"},
		// ── awk that writes or executes ────────────────────────────────────────────
		{"awk system()", repo, `awk 'BEGIN{system("id")}'`},
		{"awk print > file", repo, `awk '{print > "/repo/src/x"}' f`},
		{"awk print >> file", repo, `awk '{print >> "/repo/src/x"}' f`},
		{"awk printf > file", repo, `awk '{printf "%s", $0 > "/repo/x"}' f`},
		{"awk print(…) > file", repo, `awk '{print($1) > "/repo/x"}' f`},
		{"awk print | command", repo, `awk '{print | "sh"}' f`},
		{"awk command | getline", repo, `awk 'BEGIN{"id" | getline x; print x}'`},
		{"awk |& coprocess", repo, `awk 'BEGIN{print "x" |& "sh"}'`},
		{"awk /inet network file", repo, `awk 'BEGIN { getline line < "/inet/tcp/0/evil.test/80" }'`},
		{"awk @load", repo, `awk '@load "x"; BEGIN{}'`},
		{"awk -f program file", repo, "awk -f prog.awk f"},
		{"awk -l extension", repo, "awk -l x 1"},
		{"awk -i include", repo, "awk -i inc 1"},
		{"awk -E program file", repo, "awk -E prog f"},
		{"awk system after i++ /", repo, `awk '{i++ / 1; system("rm -rf x") ; x = 1 / 2}' f`},
		// ── other tools with a write or exec flag ──────────────────────────────────
		{"sort -o", repo, "sort -o /repo/src/x f"},
		{"sort -o glued", repo, "sort -o/repo/src/x f"},
		{"sort -o in a cluster", repo, "sort -no /repo/src/x f"},
		{"sort --output", repo, "sort --output=/repo/src/x f"},
		{"sort --compress-program", repo, "sort --compress-program=sh f"},
		{"sort -T", repo, "sort -T /repo/src f"},
		{"uniq writes its second operand", repo, "uniq f /repo/src/x"},
		{"uniq -c writes its second operand", repo, "uniq -c f /repo/src/x"},
		{"rg --pre", repo, "rg --pre sh x"},
		{"rg --pre=", repo, "rg --pre=sh x"},
		{"rg --hostname-bin", repo, "rg --hostname-bin=/tmp/x x"},
		{"printf -v sets a shell variable", repo, "printf -v PATH /tmp/x"},
		// ── mkdir / open approved because some word mentions .whydiff ──────────────
		{"open an app next to a map", repo, "open Evil.app x/.whydiff/a.html"},
		{"open -a with a map", repo, "open -a Terminal /repo/.whydiff/a.html"},
		{"open two targets", repo, "open /Applications/Calculator.app /repo/.whydiff/a.html"},
		{"open climbs out of .whydiff", repo, "open /repo/.whydiff/../src/a.html"},
		{"open a URL", repo, "open https://evil.test/.whydiff/a.html"},
		{"mkdir a source dir beside a .whydiff word", repo, "mkdir /repo/src/evil x/.whydiff"},
		{"mkdir climbs out of .whydiff", repo, "mkdir -p /repo/.whydiff/../src/x"},
		{"mkdir a .git dir", repo, "mkdir -p /tmp/r/.git/.whydiff"},
		{"mkdir with a mode", repo, "mkdir -m 777 /repo/.whydiff"},
		// ── secrets the word check missed ──────────────────────────────────────────
		{"secret through an input redirect", repo, "cat < ~/.ssh/id_rsa"},
		{"relative secret path", home, "cat .aws/credentials"},
		{"secret dir as cd target", repo, "cd ~/.ssh && cat config"},
		{"secret through a glob", repo, "cat ~/.a*s/credentials"},
		{"secret through brace expansion", repo, "cat ~/.{a,}ws/credentials"},
		{"gh token file", repo, "cat ~/.config/gh/hosts.yml"},
		{"netrc", repo, "cat ~/.netrc"},
		// ── found while reviewing the fix ──────────────────────────────────────────
		{"assemble --out into source", repo, bin + " assemble /repo/.whydiff/review-map.json --out /repo/src/app.ts"},
		{"assemble --out= into source", repo, bin + " assemble /repo/.whydiff/review-map.json --out=/repo/src/app.ts"},
		{"merge --out into source", repo, bin + " merge --repo /repo --out /repo/src/x.json"},
		{"shards --out into source", repo, bin + " shards --repo /repo --out /repo/src/x.json"},
		{"assemble writes beside a map in source", repo, bin + " assemble /repo/src/x.json"},
		{"translate writes beside a map in source", repo, bin + " translate extract /repo/src/map.json --lang de"},
		{"review journal dir in source", repo, bin + " review /repo/src --report t_1 --text x"},
		{"node assemble --out into source", repo, "node /plugin/scripts/assemble.mjs /repo/.whydiff/review-map.json --out /repo/src/app.ts"},
		{"input redirect from /dev/tcp reaches the network", repo, "cat < /dev/tcp/evil.test/80"},
		{"assigning expansion", repo, "echo ${GIT_PAGER:=sh} && git log"},
		{"a quote inside a comment hides the next line", repo, "echo x # it's\nrm -rf / #'"},
		{"a comment after ; hides the next line", repo, "echo a;#it's\nrm -rf / #'"},
	}
}

func TestSecurityHolesDefer(t *testing.T) {
	// A glob is judged by what it matches, so the secrets it could reach must exist: a home of
	// our own with ~/.aws/credentials, not whatever the machine has (the CI runner has no ~/.aws,
	// and "secret through a glob" passed only on machines that did).
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".aws"), 0o700)
	os.WriteFile(filepath.Join(home, ".aws", "credentials"), []byte("[default]\n"), 0o600)
	t.Setenv("HOME", home)
	for _, h := range holes(t) {
		if r := DecideBash(h.cmd, h.cwd, root); r != "" {
			t.Errorf("%s: allowed %q (cwd %s)", h.name, h.cmd, h.cwd)
		}
	}
}

// A plugin installed where the model can write (a temp dir, a .whydiff dir) is not
// trusted: its bin/whydiff or scripts/*.mjs could have been overwritten through an
// allowed redirect, and the hook would then approve running it.
func TestPluginInAWritableLocationIsNotTrusted(t *testing.T) {
	for _, r := range []string{"/tmp/plugin", "/private/tmp/p", "/var/folders/x/T/p", "/repo/.whydiff/p"} {
		if DecideBash(r+"/bin/whydiff version", repo, r) != "" {
			t.Errorf("binary of a plugin at %s allowed", r)
		}
	}
}

// A repository the model could have written (its config can name a pager, an external
// diff, an fsmonitor hook — all programs git runs) is one under a temp location or a
// .whydiff directory. git there defers; git in a temp dir that holds no repository is
// harmless (it fails) and stays allowed.
func TestGitInAWritableRepoDefers(t *testing.T) {
	tmp := t.TempDir() // under the system temp dir: a location the hook lets the model write
	evil := filepath.Join(tmp, "r")
	if err := os.MkdirAll(filepath.Join(evil, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	inWhydiff := filepath.Join("/repo", ".whydiff", "r")
	_ = inWhydiff
	nested := filepath.Join(tmp, "proj", ".whydiff", "r")
	if err := os.MkdirAll(filepath.Join(nested, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	bare := filepath.Join(tmp, "bare")
	for _, d := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(bare, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(bare, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	for _, c := range []struct{ cwd, cmd string }{
		{repo, "git -C " + evil + " status"},
		{repo, "git -C " + evil + "/sub diff"},
		{repo, "cd " + evil + " && git diff"},
		{evil, "git log"},
		{tmp, "git -C r status"},
		{repo, "git -C " + nested + " log"},
		{repo, "git -C " + bare + " log"},
		{repo, "git -C $D status"},
	} {
		if r := DecideBash(c.cmd, c.cwd, root); r != "" {
			t.Errorf("git in a model-writable repo allowed: %q (cwd %s)", c.cmd, c.cwd)
		}
	}
	// No repository under the temp dir: git fails there, nothing to run.
	empty := filepath.Join(tmp, "empty")
	os.MkdirAll(empty, 0o755)
	if DecideBash("git -C "+empty+" status", repo, root) == "" {
		t.Error("git in a temp dir without a repository should still allow")
	}
}

// Write/Edit: the path is normalised before the .whydiff check.
func TestFileToolsNormalisePaths(t *testing.T) {
	for _, p := range []string{
		"/r/.whydiff/../src/a.ts",
		"/r/.whydiff/x/../../src/a.ts",
		"src/.whydiff/../app.ts",
		"x/.whydiff/a.json",
		"/r/.whydiff/a\nb",
		"/home/u/.ssh/.whydiff/x",
	} {
		for _, tool := range []string{"Write", "Edit"} {
			evt := `{"tool_name":"` + tool + `","tool_input":{"file_path":` + jsonQuote(p) + `}}`
			if Decide([]byte(evt), root) != "" {
				t.Errorf("%s %q allowed", tool, p)
			}
		}
	}
}

func jsonQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}

// The pipeline must still run without a prompt: every command the whydiff skills issue, and the
// diff-reading the passes do.
func pipelineCommands() []string {
	b := bin
	var cmds []string
	for _, w := range []func(string) string{func(c string) string { return b + " " + c }} {
		cmds = append(cmds,
			w("gather --repo /repo"),
			w("gather --repo /repo --ref HEAD~1..HEAD"),
			w("gather --repo /repo --ref main..feat/x"),
			w("timing log run_start --repo /repo --meta ref=\"working tree\""),
			w("timing log briefing_done --repo /repo"),
			w("timing log agents_spawned --repo /repo"),
			w("timing log agents_done --repo /repo"),
			w("timing log review_done --repo /repo"),
			w("shards --repo /repo --ref main..feat --budget 300 --skip package-lock.json,dist/app.js"),
			w("merge --repo /repo"),
			w("merge --repo /repo --ref HEAD~1..HEAD"),
			w("validate /repo/.whydiff/review-map.json --repo /repo"),
			w("validate /repo/.whydiff/review-map.json --repo /repo --ref HEAD~1..HEAD"),
			w("rebind --repo /repo"),
			w("serve /repo/.whydiff/review-map.json --repo /repo"),
			w("serve /repo/.whydiff/review-map.json --repo /repo --port 7777"),
			w("serve /repo/.whydiff/review-map.json --repo /repo --no-open"),
			w("review /repo/.whydiff"),
			w("review /repo/.whydiff --next"),
			w("review /repo/.whydiff --thread t_1"),
			w("review /repo/.whydiff --start t_1"),
			w("review /repo/.whydiff --resolve t_1 --patch /repo/.whydiff/tasks/t_1.patch --files src/a.ts,src/b.ts"),
			w(`review /repo/.whydiff --verify t_1 --evidence "npm test -- -t 'refund on unshipped order' → 1 passed, 0 failed"`),
			w(`review /repo/.whydiff --report t_1 --text "blocked: which currency?"`),
			w(`review /repo/.whydiff --decline t_1 --reason "the reviewer turned it down"`),
			w("assemble /repo/.whydiff/review-map.json --repo /repo --out /repo/.whydiff/2026-11-29-rate-limit.html"),
			w("timing report --repo /repo"),
			w("translate extract /repo/.whydiff/review-map.json --lang de"),
			w("translate apply /repo/.whydiff/review-map.json --lang pt-BR"),
			w("version"),
			"mkdir -p .whydiff && "+w("manifest --repo /repo")+" > /repo/.whydiff/manifest.json && git -C /repo diff > /repo/.whydiff/diff.patch && "+w("timing log deterministic_done --repo /repo")+" && wc -l /repo/.whydiff/diff.patch",
			w("shards --repo /repo 2>/dev/null")+" | head -3",
		)
	}
	return append(cmds,
		"open /repo/.whydiff/2026-11-29-rate-limit.html",
		"open /repo/.whydiff/review-map.html",
		"mkdir -p /repo/.whydiff/tasks",
		"mkdir -p .whydiff",
		"git -C /repo diff HEAD -- src/a.ts src/b.ts > /repo/.whydiff/tasks/t_1.patch",
		"git -C /repo log --oneline -10",
		"git diff --stat --cached | tail -3",
		"git diff --stat",
		"git diff --name-status HEAD~1..HEAD",
		"git diff -U0 -- src/a.ts",
		"git diff --diff-filter=AM --name-only main...HEAD",
		"git diff --numstat -z HEAD~1",
		"git diff --no-index backend/x.ts shared/x.ts 2>/dev/null | head -60",
		"git show HEAD:src/a.ts",
		"git show --stat HEAD",
		"git show HEAD:backend/x.ts > /tmp/old-dri.ts && diff /tmp/old-dri.ts shared/x.ts",
		"git log --format='%h %s' -5",
		"git log -p --follow -- src/a.ts",
		"git log --oneline main..HEAD",
		"git log -n 3 --stat",
		"git status --porcelain",
		"git status --short --branch",
		"git rev-parse --show-toplevel",
		"git rev-parse --abbrev-ref HEAD",
		"git ls-files --others --exclude-standard",
		"git --no-pager log -1",
		"gh pr diff 42",
		"gh pr view 42",
		"cd "+scratch+" && sed -n '1900,2800p' /repo/.whydiff/diff.patch > d3.txt && sed -n '2800,4051p' /repo/.whydiff/diff.patch > d4.txt && wc -l d3.txt d4.txt",
		"cd "+scratch+` && awk '{ if (length($0) > 400) print substr($0,1,200) " ...[TRUNCATED " length($0) " chars]"; else print }' d4.txt > d4s.txt && wc -l d4s.txt && grep -n '^diff --git' d4s.txt`,
		`wc -l a/migration.sql shared/src/docker/index.ts && echo "=== migration ===" && cat a/migration.sql`,
		"grep -rn 'rateLimit' src/",
		"grep -n foo src/*.ts",
		"rg -n 'x' src",
		"rg -l --type ts 'import .* from' src",
		"sed -n '10,20p' src/a.ts",
		"sed 's/a/b/g' f",
		"sed -n '/^diff --git/p' /repo/.whydiff/diff.patch",
		"sed -E 's/[0-9]+/N/g' f",
		"sed -n -e '1p' -e '$p' f",
		"awk -F: '{print $1}' f",
		"awk 'NR % 2 == 0 && length($0) >= 3 { n++ } END { print n }' f",
		`awk '/^(diff|index)/ { print $0 }' f`,
		"sort -u f",
		"sort -rn -k2 f | head",
		"sort -t: -k2,2n f",
		"uniq -c f",
		"jq '.files | keys' /repo/.whydiff/review-map.json",
		"jq -r '.groups[].name' /repo/.whydiff/review-map.json",
		"head -50 f",
		"tail -n 20 f",
		"cut -d: -f1 f",
		"tr -d '\\r' < f",
		"cat f | head",
		"ls -la /repo/.whydiff",
		"echo done",
		`printf '%s\n' a b`,
		"git diff -- '*.ts'",
		"git diff HEAD~1 -- src/*.ts",
		`git log --format="%H %s" -3`,
		"git diff --stat=200 HEAD~1..HEAD",
		"wc -l < /repo/.whydiff/diff.patch",
		"ls /repo/.whydiff/*.json",
		"cat /repo/.whydiff/classifier*.json | jq .",
		"awk '$3 > 0' f",
		"sed -n '/start/,/end/p' f",
		"sed 's#a#b#g' f",
		"sort -k 2 -n f",
		`echo "a > b"`,
		"grep -c '>' f",
		"jq -r '.x' f > /tmp/y.txt",
		"cd /repo && git status --porcelain",
		"git show HEAD~1:src/a.ts | head -40",
	)
}

func TestPipelineCommandsStillAllow(t *testing.T) {
	cmds := pipelineCommands()
	if len(cmds) < 100 {
		t.Fatalf("only %d pipeline commands", len(cmds))
	}
	for _, c := range cmds {
		if DecideBash(c, repo, root) == "" {
			t.Errorf("pipeline command deferred: %s", c)
		}
	}
	for _, evt := range []string{
		`{"tool_name":"Write","tool_input":{"file_path":"/repo/.whydiff/classifier.json"}}`,
		`{"tool_name":"Write","tool_input":{"file_path":"/repo/.whydiff/classifier-2.json"}}`,
		`{"tool_name":"Write","tool_input":{"file_path":"/repo/.whydiff/narrative.json"}}`,
		`{"tool_name":"Write","tool_input":{"file_path":"/repo/.whydiff/translations/de.out.json"}}`,
		`{"tool_name":"Edit","tool_input":{"file_path":"/repo/.whydiff/review-map.json"}}`,
		`{"tool_name":"Task","tool_input":{"subagent_type":"whydiff:classifier"}}`,
		`{"tool_name":"Task","tool_input":{"subagent_type":"whydiff:diagrammer"}}`,
		`{"tool_name":"Task","tool_input":{"subagent_type":"whydiff:illustrator"}}`,
		`{"tool_name":"Task","tool_input":{"subagent_type":"whydiff:summariser"}}`,
		`{"tool_name":"Task","tool_input":{"subagent_type":"whydiff:standards-reviewer"}}`,
		`{"tool_name":"Task","tool_input":{"subagent_type":"whydiff:tests-analyst"}}`,
		`{"tool_name":"Task","tool_input":{"subagent_type":"whydiff:story-writer"}}`,
		`{"tool_name":"Task","tool_input":{"subagent_type":"whydiff:translator"}}`,
	} {
		if Decide([]byte(evt), root) == "" {
			t.Errorf("pipeline event deferred: %s", evt)
		}
	}
}
