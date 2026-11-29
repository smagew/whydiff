package serve

import (
	"path/filepath"
	"strings"

	"github.com/smagew/whydiff/internal/review"
)

const bt = "`"
const fence = "```"

// anchorBlock is what the anchor was attached to, rendered for the model. The page sends the
// text it had on screen, so the answer is grounded in what the reviewer actually saw.
func anchorBlock(a *review.Obj) string {
	lines := []string{"Anchor kind: " + str(or(a.Get("kind"), "unknown"))}
	if l := a.Get("label"); truthy(l) {
		lines = append(lines, "Anchor label: "+str(l))
	}
	if f := a.Get("files"); length(f) > 0 {
		lines = append(lines, "Files behind the anchor: "+join(f, ", "))
	}
	if q := a.Get("quote"); truthy(q) {
		lines = append(lines, "Exact text the reviewer selected:\n\"\"\"\n"+str(q)+"\n\"\"\"")
	}
	if c := a.Get("context"); truthy(c) {
		lines = append(lines, "Surrounding content shown on screen:\n\"\"\"\n"+str(c)+"\n\"\"\"")
	}
	return strings.Join(lines, "\n")
}

type hist struct{ request, response any }

// groundingBlock is what all three prompts share: where the map, the repo and the patch are,
// and the standing rule that the code outranks the map.
func (s *Server) groundingBlock(anchor *review.Obj, history []hist) string {
	h := ""
	if len(history) > 0 {
		parts := make([]string, len(history))
		for i, x := range history {
			parts[i] = str(x.request) + "\n→ " + str(x.response)
		}
		h = "\nEarlier in this thread:\n" + strings.Join(parts, "\n\n") + "\n"
	}
	return `The review map (the report's own data, including the causal story, per-file explanations, standards findings, test gaps and user stories) is on disk at:
  ` + s.mapPath + `
The repository it describes is your working directory: ` + s.repo + `
The diff it describes is at ` + filepath.Join(filepath.Dir(s.mapPath), "diff.patch") + ` when present.

Read whatever you need from those first — the map, then the actual code. The map is a model's analysis and can be wrong; when the code contradicts it, the code wins and you should say so.

` + anchorBlock(anchor) + `
` + h
}

func langOr(anchor *review.Obj, dflt string) string { return str(or(anchor.Get("lang"), dflt)) }

func (s *Server) buildPrompt(anchor *review.Obj, question string, history []hist) string {
	return `You are answering a reviewer's question asked from inside a whydiff change map — an interactive report about a specific git diff.

The reviewer selected something in that report and asked about it. Answer THAT question, about THIS diff.

` + s.groundingBlock(anchor, history) + `
Reviewer's question:
"""
` + question + `
"""

Answer in ` + langOr(anchor, "the same language as the question") + `. Be direct and specific: cite concrete file:line references, and prefer showing the two or three lines that settle the question over describing them. If the honest answer is that the report is wrong, or that the code cannot be determined without running it, say that plainly. Keep it under 250 words unless the question genuinely needs more. Plain prose and short code snippets only — no headings, no preamble like "Great question".

Two things to keep out of the reply. Never discuss your own tools, permissions, session or connectors: the reviewer is reading a report, not administering you, and this run is read-only by design. And if what they said is really a request to change something rather than a question, answer what would have to change and say in one closing line that **Instruct** plans it and **Options** offers alternatives — they are one click away in the same panel, and a task can be opened straight from your answer.`
}

// buildPlanPrompt is the instruct prompt. The reviewer is telling you to change something;
// the reply is a PLAN they approve or turn down, never an edit — which is also enforced
// structurally, by the read-only tool allowlist this server spawns the CLI with.
func (s *Server) buildPlanPrompt(anchor *review.Obj, instruction string, history []hist) string {
	return `You are planning a change for a reviewer who is reading a whydiff change map — an interactive report about a specific git diff.

The reviewer selected something in that report and told you what they want changed. Produce a PLAN for that change. Do NOT change anything: you have read-only tools, and the reviewer approves the plan before any work starts.

` + s.groundingBlock(anchor, history) + `
Reviewer's instruction:
"""
` + instruction + `
"""

Reply in ` + langOr(anchor, "the same language as the instruction") + `, as plain prose under 200 words, covering exactly these, in this order:
- what you would change, file by file — ` + bt + `path` + bt + `: what happens there;
- how it will be proved done: an existing or new test, a user story that must flip to delivered, or a standards finding that must disappear;
- what could break — name files outside the diff when the blast radius reaches them;
- anything you must have answered before starting. If the instruction is ambiguous, ASK instead of guessing, and say plainly that the plan is provisional.

Then, as the very last thing in your reply with nothing after it, one fenced json block:
` + fence + `json
{"spec": "one sentence: what must change", "acceptance": {"type": "test|story|finding|manual", "name|key|what": "…"}, "files": ["path"], "risks": ["…"], "questions": ["…"]}
` + fence + `
Acceptance rules: type "test" with the test ` + bt + `name` + bt + ` when a test can prove it; "story" with the story ` + bt + `key` + bt + ` from the map when a user story must flip; "finding" with the finding ` + bt + `key` + bt + ` when a standards finding must disappear; "manual" with ` + bt + `what` + bt + ` the reviewer must check, only when nothing else can prove it. Use no other fenced blocks anywhere in the reply.`
}

// buildProposePrompt is the propose prompt. Unlike a plan, this is not asked for in words: the
// reviewer clicked a finding the map itself reported, and the answer is a small set of
// genuinely different ways to deal with it — including doing nothing.
func (s *Server) buildProposePrompt(anchor *review.Obj, finding string, history []hist) string {
	return `You are offering a reviewer options for a problem a whydiff change map reported about a specific git diff.

The reviewer clicked that finding and wants ways to deal with it. Do NOT change anything: you have read-only tools, and the reviewer decides.

` + s.groundingBlock(anchor, history) + `
The finding to answer: ` + finding + `

Give TWO or THREE options that differ in KIND, not in wording:
- "local" — fix the symptom where it shows. Cheapest, narrowest.
- "root" — fix the invariant that let it happen. More expensive, wider blast radius.
- "document" — do not change the behaviour; pin it with a test or a note so it is deliberate.
Never give two options of the same kind, and never pad: if the honest answer is that nothing should change, return no options and say why in "noFixNeeded" instead.

Reply in ` + langOr(anchor, "the language of the report") + `: first ONE sentence of prose on what is actually wrong here (or that nothing is), then, as the very last thing with nothing after it, one fenced json block:
` + fence + `json
{"variants": [{"kind": "local|root|document", "what": "what you would do, one sentence", "cost": "how much work", "risk": "what it risks", "blast": ["paths outside the diff it touches"], "acceptance": {"type": "test|story|finding|manual", "name|key|what": "…"}}], "noFixNeeded": null}
` + fence + `
Every option needs an ` + bt + `acceptance` + bt + ` — the criterion the finished work would be judged by: type "test" with the test ` + bt + `name` + bt + `, "story" with a ` + bt + `key` + bt + ` from the menu below that must flip to delivered, "finding" with a ` + bt + `key` + bt + ` from the menu that must disappear, or "manual" with ` + bt + `what` + bt + ` the reviewer must check.
` + s.keyMenu() + `
Use no other fenced blocks anywhere in the reply.`
}

// buildWorkPrompt is the worker's brief: one agreed task, done in a throwaway worktree.
func (s *Server) buildWorkPrompt(task *review.Obj, thread []*review.Obj, wt *worktree) string {
	untracked := ""
	if len(wt.untracked) > 0 {
		u := wt.untracked
		if len(u) > 20 {
			u = u[:20]
		}
		untracked = "\nUntracked files did not come along: " + strings.Join(u, ", ") + ". Do not recreate them; if the task genuinely needs one, stop and say so."
	}
	acc := task.Get("acceptance")
	anchor := task.Get("anchor")
	where := str(or(get(anchor, "label"), get(anchor, "key")))
	if f := get(anchor, "files"); length(f) > 0 {
		where += "\nFiles named in the discussion: " + join(f, ", ")
	}
	lines := make([]string, len(thread))
	for i, n := range thread {
		lines[i] = "[" + str(n.Get("by")) + " " + str(n.Get("kind")) + "] " + jsSlice(collapse(str(n.Get("text"))), 0, 700)
	}
	discussion := strings.Join(lines, "\n")
	if discussion == "" {
		discussion = "(nothing beyond the task itself)"
	}
	return `You are doing one agreed task from a whydiff code review, inside a throwaway git worktree.

Your working directory is a COPY of the reviewer's tree (seeded from ` + wt.seeded + `). Change it freely: nothing here touches their checkout. Do NOT commit, and do not create branches or worktrees.` + untracked + `

The review map that discussed this change is at ` + s.mapPath + ` (read-only reference; the code in your working directory is the ground truth when they disagree).

THE TASK
` + str(task.Get("spec")) + `

PROVED DONE BY
` + str(get(acc, "type")) + `: ` + str(or(or(get(acc, "name"), get(acc, "key")), get(acc, "what"))) + `

WHERE IT WAS DISCUSSED
` + where + `

THE DISCUSSION THAT PRODUCED IT
` + discussion + `

RULES
- The task above is the boundary. If the work turns out to need something nobody agreed to — a refactor, a new dependency, a schema change — do NOT do it: stop and explain what is needed and why.
- If the discussion leaves a question that has to be answered before this can be done right, do not guess: stop and ask it.
- When the criterion names a test, write or run it. Report what you actually ran and what it printed; never claim a pass you did not see.
- Match the surrounding code: its conventions, its naming, its comment density.

Finish with a short report in ` + str(or(get(anchor, "lang"), "the language of the discussion above")) + `: what you changed file by file, what you ran and its result, and anything you deliberately did not do. Plain prose, under 200 words.`
}
