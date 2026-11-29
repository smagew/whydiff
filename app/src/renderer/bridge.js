// The renderer's only bridge to the app: `window.api`. Under Electron the preload defines it
// (src/preload/index.js); under Wails this shim defines the same surface over the Go bindings
// (window.go.main.App, see app/app.go) and the Wails events, so the components never know
// which host they run in. Methods resolve the binding at call time: the Wails runtime may
// finish wiring `window.go` after this module is evaluated.
const go = () => {
  const app = window.go && window.go.main && window.go.main.App
  if (!app) throw new Error('the app bridge is not ready')
  return app
}
const call = (name) => (...args) => go()[name](...args)
const on = (event) => (cb) => window.runtime.EventsOn(event, cb)

if (!window.api && window.go) {
  window.api = {
    listProjects: call('ListProjects'),
    addLocal: call('AddLocal'),
    addGithub: call('AddGithub'),
    removeProject: call('RemoveProject'),

    gitState: (repo, opts) => go().GitState(repo, opts || {}),
    moreCommits: (repo, opts) => go().MoreCommits({ repo, ...(opts || {}) }),
    branches: call('Branches'),
    compareRange: (repo, base, head) => go().CompareRange({ repo, base, head }),
    rangeForCommit: (repo, hash) => go().RangeForCommit({ repo, hash }),
    analyze: call('Analyze'),
    cancelAnalyze: call('CancelAnalyze'),
    preflight: call('Preflight'),
    lastRunLog: call('LastRunLog'),
    openClaudeInstall: call('OpenClaudeInstall'),
    openGithub: call('OpenGithub'),
    onAnalyzeProgress: on('analyze:progress'),

    analysesForProject: call('AnalysesForProject'),
    latestAnalyses: (limit) => go().LatestAnalyses(limit || 8),
    openAnalysis: (id, opts) => go().OpenAnalysis(id, opts || {}),
    exportAnalysis: call('ExportAnalysis'),
    exportAnalysisPdf: (id, opts) => go().ExportAnalysisPdf(id, opts || {}),
    removeAnalysis: call('RemoveAnalysis'),

    tokenStatus: call('TokenStatus'),
    setToken: call('SetToken'),
    clearToken: call('ClearToken'),

    getTheme: call('GetTheme'),
    setTheme: call('SetTheme'),
    getReportLang: call('GetReportLang'),
    setReportLang: call('SetReportLang'),

    appVersion: call('AppVersion'),
    checkUpdate: call('CheckUpdate'),
    openRelease: call('OpenRelease'),

    resolveProject: call('ResolveProject'),
    cloneProject: call('CloneProject'),
    listPRs: call('ListPRs'),
    rangeForPr: (repo, number, baseRef) => go().RangeForPr({ repo, number, baseRef }),
    onCloneProgress: on('clone:progress'),
  }
}
