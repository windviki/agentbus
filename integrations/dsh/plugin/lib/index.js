/**
 * agentbus —— DeepSeek Harness (DSH) plugin.
 *
 * Bridges one DSH Host process to the local agentbus daemon, so sessions in
 * this host can discover and message sessions of other CLIs (Claude Code,
 * ZCode, another DSH host) through the same bus.
 *
 * The plugin is a thin client: every behaviour reuses the `agentbus hook`
 * entrypoint, so the framing text (session contract, peer-vs-user provenance,
 * reply hints) and the delivery ladder stay identical to the hook-based
 * integrations:
 *
 *   agent/created        -> `agentbus hook` SessionStart, inject contract+roster
 *   agent/pre-step       -> `agentbus hook` UserPromptSubmit (turn boundary)
 *   tools/post-execute   -> `agentbus hook` PostToolUse (same-step injection)
 *   agent/turn-stopping  -> `agentbus hook` Stop (urgent / direct request => steer/continue)
 *   agent/disposed       -> `agentbus leave`
 *   per-agent watcher    -> long-poll; steer active turns, wake for idle request/urgent
 *
 * Plus native tools: agentbus_who / peers / send / ask / reply / announce /
 * inbox / receipt / state / primer. Nothing in the host is blocked on the bus: every spawn is guarded,
 * time-bounded and failure-tolerant (a throw inside a plugin callback would
 * take the whole Host down).
 */

import { execFileSync, spawn } from 'node:child_process'
import { appendFileSync, existsSync, realpathSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { tmpdir } from 'node:os'
import { pathToFileURL } from 'node:url'

export const name = 'agentbus'
/** Tools are always mounted by dsh-base; delivery events work regardless. */
export const inject = ['tools']

/**
 * Resolve a DSH-internal package from the running harness install. A plugin
 * loaded by absolute path sits outside the profile's node_modules, so a bare
 * `import '@deepseek-ai/...'` is not resolvable; the harness install itself is.
 */
function loaderLog(message) {
  if (process.env.AGENTBUS_DSH_DEBUG !== '1') return
  try {
    appendFileSync(join(tmpdir(), 'agentbus-dsh-loader.log'), new Date().toISOString() + ' ' + message + '\n')
  } catch {
    /* ignore */
  }
}

async function loadDshPackage(pkg) {
  const candidates = []
  loaderLog('argv[1]=' + String(process.argv[1]))
  if (process.env.DSH_INSTALL_ROOT) {
    candidates.push(join(process.env.DSH_INSTALL_ROOT, 'node_modules', pkg, 'lib', 'index.js'))
  }
  let bin = process.argv[1] || ''
  try {
    bin = realpathSync(bin)
  } catch {
    /* keep the raw path */
  }
  if (bin) candidates.push(join(dirname(bin), '..', 'node_modules', pkg, 'lib', 'index.js'))
  if (process.env.DSH_HOME) {
    candidates.push(join(process.env.DSH_HOME, 'profiles', 'web', 'node_modules', pkg, 'lib', 'index.js'))
  }
  for (const candidate of candidates) {
    try {
      if (!existsSync(candidate)) {
        loaderLog(pkg + ': missing ' + candidate)
        continue
      }
      loaderLog(pkg + ': loading ' + candidate)
      const mod = await import(pathToFileURL(candidate).href)
      loaderLog(pkg + ': keys=' + Object.keys(mod).slice(0, 8).join(',') + ' defineTool=' + typeof mod.defineTool)
      return mod
    } catch (error) {
      loaderLog(pkg + ': failed ' + candidate + ' ' + String(error))
    }
  }
  loaderLog(pkg + ': NOT FOUND')
  return null
}

const llmPackage = await loadDshPackage('@deepseek-ai/dsh-llm')
const toolsPackage = await loadDshPackage('@deepseek-ai/dsh-tools')
const createUserMessage = llmPackage?.createUserMessage
const defineTool = toolsPackage?.defineTool

const BIN = process.env.AGENTBUS_BIN || 'agentbus'
const HOME = process.env.AGENTBUS_HOME || ''

export function resolveCliCommand(bin) {
  if (process.platform !== 'win32') return { file: bin, args: [] }
  if (/\.exe$/i.test(bin)) return { file: bin, args: [] }
  if (/\.[cm]?js$/i.test(bin)) return { file: process.execPath, args: [bin] }
  const locations = []
  if (bin === 'agentbus') {
    try {
      locations.push(...execFileSync('where.exe', ['agentbus'], { encoding: 'utf8', windowsHide: true })
        .split(/\r?\n/).map((line) => line.trim()).filter(Boolean))
    } catch {
      return { file: bin, args: [] }
    }
  } else {
    locations.push(bin)
  }
  for (const location of locations) {
    if (/\.exe$/i.test(location)) return { file: location, args: [] }
    if (/\.[cm]?js$/i.test(location)) return { file: process.execPath, args: [location] }
    const modules = join(dirname(location), 'node_modules', '@aixyzstudio')
    const native = join(modules, `agentbus-cli-win32-${process.arch}`, 'bin', 'agentbus.exe')
    if (existsSync(native)) return { file: native, args: [] }
    const nestedNative = join(
      modules, 'agentbus-cli', 'node_modules', '@aixyzstudio',
      `agentbus-cli-win32-${process.arch}`, 'bin', 'agentbus.exe',
    )
    if (existsSync(nestedNative)) return { file: nestedNative, args: [] }
    const launcher = join(modules, 'agentbus-cli', 'bin', 'agentbus.js')
    if (existsSync(launcher)) return { file: process.execPath, args: [launcher] }
    if (/\.(cmd|bat)$/i.test(location)) {
      return { file: process.env.ComSpec || 'cmd.exe', args: ['/d', '/c', location] }
    }
  }
  if (/\.(cmd|bat)$/i.test(bin)) {
    return { file: process.env.ComSpec || 'cmd.exe', args: ['/d', '/c', bin] }
  }
  return { file: bin, args: [] }
}

const cliCommand = resolveCliCommand(BIN)
const DEFAULT_TIMEOUT_MS = 5000

/** Optional support logging: AGENTBUS_DSH_DEBUG=1 writes to stderr via ctx.logger. */
let debugSink = null
function dbg(message) {
  if (process.env.AGENTBUS_DSH_DEBUG !== '1') return
  try {
    if (debugSink) debugSink(message)
  } catch {
    /* ignore */
  }
}
const ASK_TIMEOUT_MS = 180000
const WATCH_WAIT_MS = 30000

function sessionKey(agent) {
  const id = String(agent?.session?.id ?? '')
  return id.startsWith('sid:') ? id : 'sid:' + id
}

function envFor(agent) {
  const env = {
    ...process.env,
    AGENTBUS_AGENT: 'dsh',
    AGENTBUS_SESSION_ID: sessionKey(agent),
  }
  if (HOME) env.AGENTBUS_HOME = HOME
  return env
}

/**
 * Run the agentbus CLI. Never rejects: resolves {code, stdout, stderr} with
 * code -1 when the process could not be started or timed out.
 */
function runCli(args, agent, { input, timeoutMs = DEFAULT_TIMEOUT_MS } = {}) {
  return new Promise((resolve) => {
    let child
    try {
      child = spawn(cliCommand.file, [...cliCommand.args, ...args], {
        env: envFor(agent),
        stdio: ['pipe', 'pipe', 'pipe'],
        windowsHide: true,
      })
    } catch (error) {
      resolve({ code: -1, stdout: '', stderr: String(error) })
      return
    }
    let stdout = ''
    let stderr = ''
    let settled = false
    const finish = (result) => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      resolve(result)
    }
    const timer = setTimeout(() => {
      try { child.kill('SIGKILL') } catch { /* ignore */ }
      finish({ code: -1, stdout, stderr: stderr + '\n(timeout)' })
    }, timeoutMs)
    child.stdout.setEncoding('utf8')
    child.stderr.setEncoding('utf8')
    child.stdout.on('data', (chunk) => { stdout += chunk })
    child.stderr.on('data', (chunk) => { stderr += chunk })
    child.on('error', (error) => finish({ code: -1, stdout, stderr: stderr + String(error) }))
    child.on('close', (code) => finish({ code: code ?? -1, stdout, stderr }))
    try {
      child.stdin.end(input ?? '')
    } catch {
      /* the process may have exited already */
    }
  })
}

function firstNonEmptyString(...values) {
  for (const value of values) {
    if (typeof value === 'string') {
      const trimmed = value.trim()
      if (trimmed) return trimmed
    }
  }
  return ''
}

function sessionMetadata(agent, ctx) {
  try {
    const session = agent?.session
    const header = session?.header
    const scope = ctx ?? agent?.ctx

    let serviceTitle = ''
    try {
      const snap = scope?.sessionTitle?.get?.(session)
      if (typeof snap?.title === 'string') serviceTitle = snap.title
    } catch {
      /* ignore: sessionTitle service may be absent or session may be disposed */
    }

    let projTitle = ''
    let subagentLabel = ''
    try {
      const proj = scope?.sessionProjections?.getProjections?.(session, ['title', 'subagent'])?.values
      if (typeof proj?.title === 'string') projTitle = proj.title
      if (typeof proj?.subagent?.label === 'string') subagentLabel = proj.subagent.label
    } catch {
      /* ignore: sessionProjections service may be absent */
    }

    const title = firstNonEmptyString(
      serviceTitle,
      projTitle,
      session?.title,
      header?.title,
    )
    const parentSessionId = firstNonEmptyString(
      header?.parentSession,
      header?.parentSessionId,
      header?.parentId,
      session?.parentSession,
      session?.parentSessionId,
      session?.parentId,
    )
    const isSubagent = Boolean(parentSessionId || header?.origin === 'subagent')
    const presetName = isSubagent && header?.agentPreset && header.agentPreset !== 'default'
      ? header.agentPreset
      : ''
    const agentName = firstNonEmptyString(
      agent?.name,
      subagentLabel,
      session?.name,
      header?.agentName,
      presetName,
    )

    const meta = {}
    if (title) meta.title = title
    if (agentName) meta.agent_name = agentName
    if (parentSessionId) meta.parent_session_id = parentSessionId
    return meta
  } catch {
    return {}
  }
}

export function buildHookPayload(agent, event, { state = '', waitMs = 0, ctx = null } = {}) {
  return {
    hook_event_name: event,
    session_id: String(agent?.session?.id ?? ''),
    cwd: agent?.session?.header?.cwd ?? '',
    agentbus_state: state,
    wait_ms: waitMs,
    ...sessionMetadata(agent, ctx),
  }
}

/** Run one hook event for an agent; returns the parsed hook JSON (or null). */
async function runHook(agent, event, { state = '', waitMs = 0, ctx = null } = {}) {
  const payload = JSON.stringify(buildHookPayload(agent, event, { state, waitMs, ctx }))
  const { stdout } = await runCli(['hook'], agent, {
    input: payload,
    timeoutMs: event === 'SessionStart' ? 15000 : (waitMs > 0 ? waitMs + 5000 : DEFAULT_TIMEOUT_MS),
  })
  try {
    return JSON.parse(stdout)
  } catch {
    return null
  }
}

function additionalContextOf(hookOutput) {
  const text = hookOutput?.hookSpecificOutput?.additionalContext
  return typeof text === 'string' ? text : ''
}

let fallbackSeq = 0

function relayMessage(text, form = 'relay') {
  if (createUserMessage) {
    return createUserMessage({
      content: [{ type: 'text', text }],
      source: { kind: 'agentbus', form },
    })
  }
  // Fallback when the harness packages could not be resolved: a structurally
  // identical user message. Never let a resolution problem break delivery.
  return Object.freeze({
    id: `agentbus-${Date.now().toString(36)}-${++fallbackSeq}`,
    role: 'user',
    content: Object.freeze([{ type: 'text', text }]),
    source: { kind: 'agentbus', form },
  })
}

/** Per-agent serialization: hook invocations for one session must not race. */
function makeSerial() {
  const queues = new Map()
  return (agent, task) => {
    const key = sessionKey(agent)
    const previous = queues.get(key) ?? Promise.resolve()
    const next = previous.then(task, task)
    queues.set(key, next.catch(() => {}))
    return next
  }
}

function toolAgent(exec) {
  return exec?.agent
}

function cliResultText(result) {
  if (result.code === 0) return result.stdout.trim() || '(no output)'
  return (result.stderr.trim() || result.stdout.trim() || `agentbus exited with code ${result.code}`)
}

export function apply(ctx) {
  const serial = makeSerial()
  const liveAgents = new Set()
  const watching = new Set()
  let stopped = false
  ctx.effect(() => () => { stopped = true })
  try {
    debugSink = (message) => ctx.logger?.info?.('[agentbus] ' + message)
  } catch {
    debugSink = null
  }
  dbg('mounted (tools service ' + (ctx.tools ? 'present' : 'missing') + ')')

  // 1) Session start: register on the bus, then inject contract + roster.
  ctx.on('agent/created', async ({ agent }) => {
    liveAgents.add(agent)
    try {
      const output = await serial(agent, () => runHook(agent, 'SessionStart', { ctx }))
      const text = additionalContextOf(output)
      if (text) agent.inject(relayMessage(text, 'instructions'))
    } catch {
      /* never break session creation because the bus is down */
    }
    watchAgent(agent)
  })

  // 2) Turn boundary: deliver messages queued while the session was idle.
  ctx.on('agent/pre-step', async ({ agent }, next) => {
    const decision = await next()
    if (decision?.kind !== 'enter') return decision
    try {
      const output = await serial(agent, () => runHook(agent, 'UserPromptSubmit', { ctx }))
      const text = additionalContextOf(output)
      if (text) {
        return { ...decision, messages: [...decision.messages, relayMessage(text)] }
      }
    } catch {
      /* keep the step as-is */
    }
    return decision
  })

  // 3) After each tool call: deliver messages without waiting for a new step.
  ctx.on('tools/post-execute', async (exec, result, next) => {
    const decision = await next()
    const agent = exec?.agent
    if (!agent) return decision
    try {
      const output = await serial(agent, () => runHook(agent, 'PostToolUse', { ctx }))
      const text = additionalContextOf(output)
      if (text) {
        const extra = Array.isArray(decision?.additionalContexts) ? decision.additionalContexts : []
        return { ...decision, additionalContexts: [...extra, relayMessage(text)] }
      }
    } catch {
      /* keep the tool result as-is */
    }
    return decision
  })

  // 4) Stop equivalent: an urgent message or a direct request keeps the turn alive.
  ctx.on('agent/turn-stopping', async ({ agent }) => {
    try {
      const output = await serial(agent, () => runHook(agent, 'Stop', { ctx }))
      if (output?.decision === 'block' && typeof output.reason === 'string' && output.reason) {
        agent.steer(relayMessage(output.reason))
      }
    } catch {
      /* failing to wake is better than failing the host */
    }
  })

  // 4b) Native push: one long-poll per live agent. While working, every message
  // is steered into the current turn without cancelling tools. While idle, the
  // server holds ordinary mail and returns only urgent/direct requests, whose
  // steer starts a new turn. Atomic inbox ack means this watcher and the ordinary
  // lifecycle hooks cannot both consume the same batch.
  function watchAgent(agent) {
    if (watching.has(agent)) return
    watching.add(agent)
    void (async () => {
      while (!stopped && liveAgents.has(agent)) {
        const state = agent.status === 'idle' ? 'idle' : 'working'
        const output = await runHook(agent, 'Watch', { state, waitMs: WATCH_WAIT_MS, ctx })
        if (output?.decision !== 'block' || typeof output.reason !== 'string' || !output.reason) continue
        try {
          agent.steer(relayMessage(output.reason, state === 'idle' ? 'wake' : 'push'))
        } catch {
          /* a disposal can race a completed poll; the next lifecycle event wins */
        }
      }
    })().catch(() => {}).finally(() => watching.delete(agent))
  }

  // 5) Session end: leave the bus (fire-and-forget, but never unhandled).
  ctx.on('agent/disposed', ({ agent }) => {
    liveAgents.delete(agent)
    runCli(['leave'], agent, { timeoutMs: 3000 }).catch(() => {})
  })

  // 6) Native tools.
  if (typeof defineTool === 'function') {
    const tools = ctx.tools
    const register = (definition) => ctx.effect(() => tools.register(definition))
    dbg('registering tools, defineTool=' + typeof defineTool)

    const outputText = {
      schema: { type: 'string' },
      render: (_args, value) => [{ type: 'text', text: String(value) }],
    }

    register(defineTool({
      name: 'agentbus_who',
      description: 'List AI agent sessions on the bus, working ones first: unique name, agent CLI, activity, status, worktree. ' +
        'Prefer agentbus_peers at task start; use this to search (query / sid / repo / title / agent; search includes idle sessions). ' +
        'Idle sessions are hidden by default; pass all=true to include them (an idle dsh session can be woken by a directed request).',
      parameters: {
        all: { type: 'boolean', description: 'include idle sessions (25 most recently active shown)' },
        query: { type: 'string', description: 'free text across name, title, sid, repo, status, and delegates' },
        sid: { type: 'string', description: 'filter by session ID or prefix (including swarm delegate native ID)' },
        repo: { type: 'string', description: 'filter by repo name or workspace path substring' },
        title: { type: 'string', description: 'filter by native session title or group substring' },
        agent: { type: 'string', description: 'filter by harness name (zcode, kimi, dsh, antigravity, claude-code, ...)' },
        working: { type: 'boolean', description: 'with a search filter: keep only working sessions' },
      },
      output: outputText,
      timeoutMs: 15000,
      execute: async (args, exec) => {
        const cliArgs = ['who']
        if (args?.all) cliArgs.push('--all')
        if (args?.query) cliArgs.push('--find', String(args.query))
        if (args?.sid) cliArgs.push('--sid', String(args.sid))
        if (args?.repo) cliArgs.push('--repo', String(args.repo))
        if (args?.title) cliArgs.push('--title', String(args.title))
        if (args?.agent) cliArgs.push('--agent', String(args.agent))
        if (args?.working) cliArgs.push('--working')
        return cliResultText(await runCli(cliArgs, toolAgent(exec), { timeoutMs: 10000 }))
      },
    }))

    register(defineTool({
      name: 'agentbus_peers',
      description: 'List the sessions that can conflict with you, grouped by same worktree / same repo / other, ' +
        'starting with who you are on the bus. It also lists every other working session, so run it once at task start instead of agentbus_who. ' +
        'Pass all=true to include idle peers.',
      parameters: {
        all: { type: 'boolean', description: 'include idle sessions (25 most recently active across all groups)' },
        cwd: { type: 'string', description: 'optional directory to scope peer lookup (default: session cwd)' },
        query: { type: 'string', description: 'free text across name, title, sid, repo, status, and delegates' },
        sid: { type: 'string', description: 'filter by session ID or prefix (including swarm delegate native ID)' },
        repo: { type: 'string', description: 'filter by repo name or workspace path substring' },
        title: { type: 'string', description: 'filter by native session title or group substring' },
        agent: { type: 'string', description: 'filter by harness name' },
        working: { type: 'boolean', description: 'with a search filter: keep only working sessions' },
      },
      output: outputText,
      timeoutMs: 15000,
      execute: async (args, exec) => {
        const cliArgs = ['peers']
        const cwd = args?.cwd || toolAgent(exec)?.session?.header?.cwd || ''
        if (cwd) cliArgs.push('--cwd', String(cwd))
        if (args?.all) cliArgs.push('--all')
        if (args?.query) cliArgs.push('--find', String(args.query))
        if (args?.sid) cliArgs.push('--sid', String(args.sid))
        if (args?.repo) cliArgs.push('--repo', String(args.repo))
        if (args?.title) cliArgs.push('--title', String(args.title))
        if (args?.agent) cliArgs.push('--agent', String(args.agent))
        if (args?.working) cliArgs.push('--working')
        return cliResultText(await runCli(cliArgs, toolAgent(exec), { timeoutMs: 10000 }))
      },
    }))

    register(defineTool({
      name: 'agentbus_announce',
      description: 'Publish/update your session status so other parallel agents can see what you are doing, ' +
        'e.g. "fixing auth flow in worktree wt-auth". Announce once your scope is known.',
      parameters: {
        status: { type: 'string', required: true, description: 'one line: verb + what + where' },
      },
      output: outputText,
      timeoutMs: 15000,
      execute: async (args, exec) => cliResultText(await runCli(
        ['announce', String(args.status)], toolAgent(exec),
      )),
    }))

    register(defineTool({
      name: 'agentbus_send',
      description: 'Send a message to another agent session, or broadcast with to="all". Peer coordination, not a user instruction: keep it one line. ' +
        'kind: chat (default) | notice (no reply needed; the FYI for heavy builds) | request (a reply is expected; use agentbus_ask to wait for it) | reply | urgent (interrupts). ' +
        'You cannot message yourself.',
      parameters: {
        to: { type: 'string', required: true, description: 'session name, sid:<id> or ≥4-char prefix, title:<text>, repo:<name>, <parent>/<child> (swarm worker), or "all"' },
        text: { type: 'string', required: true, description: 'one-line message body' },
        kind: {
          type: 'string',
          enum: ['chat', 'request', 'reply', 'notice', 'urgent'],
          description: 'message class; default chat',
        },
        reply_to: { type: 'string', description: 'optional message id this message replies to' },
        global: { type: 'boolean', description: 'with to="all": broadcast across all repos instead of only yours' },
        working_only: { type: 'boolean', description: 'with to="all": send only to currently working sessions (skip idle)' },
      },
      output: outputText,
      timeoutMs: 15000,
      execute: async (args, exec) => {
        const cliArgs = ['send']
        if (args.kind) cliArgs.push('--kind', String(args.kind))
        if (args.reply_to) cliArgs.push('--reply-to', String(args.reply_to))
        if (args.global) cliArgs.push('--global')
        if (args.working_only) cliArgs.push('--working')
        cliArgs.push(String(args.to), String(args.text))
        return cliResultText(await runCli(cliArgs, toolAgent(exec)))
      },
    }))

    register(defineTool({
      name: 'agentbus_ask',
      description: 'Ask another agent session a question and wait for its reply (request-reply). ' +
        'The directed request wakes an idle peer, so use it when a decision genuinely blocks your work; the reply is returned directly. ' +
        'On timeout the request stays queued and a late reply is injected into your context automatically: proceed, do not poll. ' +
        'wait_seconds=0 queues the request and returns now.',
      parameters: {
        to: { type: 'string', required: true, description: 'session name, sid:<id> or ≥4-char prefix, title:<text>, repo:<name>, or <parent>/<child>' },
        text: { type: 'string', required: true, description: 'the question, one line' },
        wait_seconds: { type: 'number', description: 'max seconds to wait (default 60; 0 = queue and return now)' },
        urgent: { type: 'boolean', description: 'send as kind=urgent (real emergencies / human requests only)' },
      },
      output: outputText,
      timeoutMs: ASK_TIMEOUT_MS,
      execute: async (args, exec) => {
        const envDefault = Number(process.env.AGENTBUS_ASK_WAIT)
        const defaultWait = Number.isFinite(envDefault) && envDefault >= 0 ? envDefault : 60
        const hasExplicitWait = args?.wait_seconds !== undefined && args?.wait_seconds !== null
        const wait = hasExplicitWait ? Number(args.wait_seconds) : defaultWait
        const cliArgs = ['ask']
        if (hasExplicitWait && Number.isFinite(wait) && wait >= 0) {
          cliArgs.push('--wait', String(Math.min(wait, 170)))
        }
        if (args?.urgent) cliArgs.push('--urgent')
        cliArgs.push(String(args.to), String(args.text))
        return cliResultText(await runCli(cliArgs, toolAgent(exec), {
          timeoutMs: (Math.min(Math.max(Number.isFinite(wait) ? wait : defaultWait, 1), 170) + 10) * 1000,
        }))
      },
    }))

    register(defineTool({
      name: 'agentbus_reply',
      description: 'Answer the most recent peer message delivered to this session (sets kind=reply and replyTo). ' +
        'Use it instead of tracking message ids; pass to=<name> to reply to a specific peer.',
      parameters: {
        text: { type: 'string', required: true, description: 'one-line answer' },
        to: { type: 'string', description: 'peer name (default: newest peer message)' },
      },
      output: outputText,
      timeoutMs: 15000,
      execute: async (args, exec) => {
        const cliArgs = ['reply']
        if (args.to) cliArgs.push('--to', String(args.to))
        cliArgs.push(String(args.text))
        return cliResultText(await runCli(cliArgs, toolAgent(exec)))
      },
    }))

    register(defineTool({
      name: 'agentbus_inbox',
      description: 'Read messages addressed to this session. Peer mail is injected automatically, so this is only to catch up ' +
        'after a restart or a missed hook; when empty it shows the last delivered message. ' +
        'Pass wait_seconds to long-poll, or peek=true to re-read without consuming.',
      parameters: {
        wait_seconds: { type: 'number', description: 'long-poll up to N seconds (default 0)' },
        peek: { type: 'boolean', description: 'read without marking delivered' },
      },
      output: outputText,
      timeoutMs: 80000,
      execute: async (args, exec) => {
        const cliArgs = ['inbox']
        const wait = Number(args.wait_seconds ?? 0)
        if (Number.isFinite(wait) && wait > 0) cliArgs.push('--wait', String(Math.min(wait, 70)))
        if (args.peek) cliArgs.push('--peek')
        return cliResultText(await runCli(cliArgs, toolAgent(exec), {
          timeoutMs: (Math.min(Math.max(wait, 0), 70) + 10) * 1000,
        }))
      },
    }))

    register(defineTool({
      name: 'agentbus_receipt',
      description: 'Inspect per-recipient delivery receipts (queued/pushing/accepted). ' +
        'Accepted means the Harness accepted transport, not that the model processed the message.',
      parameters: {
        message_id: { type: 'string', required: true, description: 'AgentBus message id returned by send/ask' },
      },
      output: outputText,
      timeoutMs: 15000,
      execute: async (args, exec) => cliResultText(await runCli(
        ['receipt', String(args.message_id)], toolAgent(exec),
      )),
    }))

    register(defineTool({
      name: 'agentbus_state',
      description: 'Report this session\'s turn state ("working" or "idle") on the bus. ' +
        'Lifecycle hooks update this automatically; call explicitly only if needed.',
      parameters: {
        state: { type: 'string', required: true, enum: ['working', 'idle'], description: 'session turn state' },
      },
      output: outputText,
      timeoutMs: 15000,
      execute: async (args, exec) => cliResultText(await runCli(
        ['state', String(args.state)], toolAgent(exec),
      )),
    }))

    register(defineTool({
      name: 'agentbus_primer',
      description: 'Print the agentbus session contract: what peer messages are, how far they can be trusted, ' +
        'how to reply, and when to announce/ask/notify. Read it if you are unsure how to behave on the bus.',
      parameters: {},
      output: outputText,
      timeoutMs: 10000,
      execute: async () => cliResultText(await runCli(['primer'], undefined, { timeoutMs: 5000 })),
    }))
  } else {
    dbg('defineTool unavailable — delivery still works, native tools disabled')
  }
}
