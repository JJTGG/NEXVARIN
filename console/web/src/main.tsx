import { Workflows } from './workflows'
import { useCallback, useEffect, useRef, useState } from 'react'
import type { FormEvent, ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { ApiError, request, scopePath, pagePath } from './api'
import type {
  Artifact,
  Connection,
  Deployment,
  Observation,
  Operation,
  Page,
  Scope,
  Session,
} from './api'
import './styles.css'

const routes = [
  ['/overview', 'Overview'],
  ['/repositories', 'Repositories'],
  ['/operations', 'Operations'],
  ['/builds', 'Builds'],
  ['/artifacts', 'Artifacts'],
  ['/deployments', 'Deployments'],
  ['/session', 'Session'],
] as const
const currentPath =
  window.location.pathname === '/' ? '/overview' : window.location.pathname
const label = (value: string) =>
  ({
    queued: 'Queued',
    running: 'Running',
    retry_wait: 'Waiting to retry',
    cancel_requested: 'Cancellation requested',
    needs_reconciliation: 'Outcome uncertain',
    succeeded: 'Succeeded',
    failed: 'Failed',
    cancelled: 'Cancelled',
    unknown: 'Unknown',
    ok: 'Available',
    unavailable: 'Unavailable',
    verified: 'Verified',
    build: 'Build',
    deploy: 'Deploy',
    cleanup: 'Cleanup',
    reconcile: 'Reconcile',
  })[value] ?? 'Unknown'
function date(value?: string) {
  if (!value) return '—'
  const d = new Date(value)
  return Number.isNaN(d.valueOf()) ? 'Unknown' : d.toLocaleString()
}
function message(error: unknown) {
  return error instanceof ApiError
    ? error.message
    : 'Unexpected response. Please try again.'
}
function Badge({ state }: { state: string }) {
  const tone = ['ok', 'succeeded', 'verified'].includes(state)
    ? 'good'
    : ['failed', 'unavailable'].includes(state)
      ? 'bad'
      : [
            'needs_reconciliation',
            'retry_wait',
            'cancel_requested',
            'unknown',
          ].includes(state)
        ? 'warn'
        : state === 'running'
          ? 'active'
          : 'neutral'
  return (
    <span className={'badge ' + tone}>
      <span className="dot" />
      {label(state)}
    </span>
  )
}
function Brand() {
  return (
    <div className="brand">
      <span className="brand-mark" aria-hidden="true">
        N
      </span>
      <div>
        <strong>NEXVARIN</strong>
        <span>Console</span>
      </div>
    </div>
  )
}
function Notice({
  children,
  error = false,
}: {
  children: ReactNode
  error?: boolean
}) {
  return (
    <div
      className={error ? 'notice error' : 'notice'}
      role={error ? 'alert' : 'status'}
    >
      {children}
    </div>
  )
}
function Login({ onLogin }: { onLogin: (s: Session) => void }) {
  const [password, setPassword] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  async function submit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    setErr('')
    try {
      const s = await request<Session>('/session', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ password }),
      })
      setPassword('')
      if (!s.authenticated || !s.csrfToken) throw new Error('Invalid session')
      onLogin(s)
    } catch (error) {
      setErr(message(error))
    } finally {
      setBusy(false)
    }
  }
  return (
    <main className="login">
      <div className="login-aside">
        <Brand />
        <div>
          <h1>Operate your infrastructure.</h1>
          <p>
            Secure access to your NEXVARIN Engine, builds and deployment
            history.
          </p>
        </div>
        <span className="dev-label">Local development</span>
      </div>
      <div className="login-panel">
        <form className="login-form" onSubmit={submit}>
          <h2>Operator sign in</h2>
          <p>Enter the password provisioned on your trusted host.</p>
          {err && <Notice error>{err}</Notice>}
          <label htmlFor="password">Password</label>
          <input
            id="password"
            type="password"
            autoComplete="current-password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            required
            maxLength={1024}
          />
          <button className="primary" disabled={busy}>
            {busy ? 'Signing in…' : 'Sign in'}
          </button>
        </form>
      </div>
    </main>
  )
}
type Loaded<T> = {
  data?: T
  loading: boolean
  error?: string
  fetchedAt?: string
}
function useResource<T>(url: string, poll?: (data: T) => boolean) {
  const [value, setValue] = useState<Loaded<T>>({ loading: true })
  const [revision, setRevision] = useState(0)
  const [failures, setFailures] = useState(0)
  useEffect(() => {
    const controller = new AbortController()
    setValue((v) => ({ ...v, loading: true, error: undefined }))
    request<T>(url, { signal: controller.signal })
      .then((data) => {
        if (!controller.signal.aborted) {
          setFailures(0)
          setValue({
            data,
            loading: false,
            fetchedAt: new Date().toISOString(),
          })
        }
      })
      .catch((error) => {
        if (!controller.signal.aborted) {
          setFailures((n) => n + 1)
          setValue((v) => ({ ...v, loading: false, error: message(error) }))
        }
      })
    return () => controller.abort()
  }, [url, revision])
  useEffect(() => {
    if (!poll || value.loading || !value.data || !poll(value.data)) return
    let timer: number | undefined
    const schedule = () => {
      window.clearTimeout(timer)
      if (document.visibilityState === 'visible')
        timer = window.setTimeout(
          () => setRevision((n) => n + 1),
          Math.min(30000, 3000 * 2 ** Math.min(failures, 4)),
        )
    }
    schedule()
    document.addEventListener('visibilitychange', schedule)
    return () => {
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', schedule)
    }
  }, [poll, value.loading, value.data, failures])
  return { ...value, refresh: () => setRevision((n) => n + 1) }
}
function Heading({
  title,
  description,
  action,
}: {
  title: string
  description: string
  action?: ReactNode
}) {
  return (
    <div className="page-heading">
      <div>
        <h1>{title}</h1>
        <p>{description}</p>
      </div>
      {action}
    </div>
  )
}
function ObservationCard({
  title,
  description,
  observation,
}: {
  title: string
  description: string
  observation?: Observation
}) {
  return (
    <article className="card observation">
      <h3>{title}</h3>
      <Badge state={observation?.state ?? 'unknown'} />
      <p>{description}</p>
      <small>Checked {date(observation?.checkedAt)}</small>
    </article>
  )
}
function OperationTable({ items }: { items: Operation[] }) {
  if (items.length === 0)
    return (
      <div className="empty">No operations recorded in the loaded results.</div>
    )
  return (
    <div className="table-scroll">
      <table>
        <thead>
          <tr>
            <th>Operation</th>
            <th>Status</th>
            <th>Revision</th>
            <th>Created</th>
          </tr>
        </thead>
        <tbody>
          {items.map((op) => (
            <tr key={op.id}>
              <td>
                <a href={'/operations/' + op.id}>{label(op.operationType)}</a>
                <small className="mono block">{op.id}</small>
              </td>
              <td>
                <Badge state={op.status} />
              </td>
              <td className="mono">
                {op.sourceRevision ? op.sourceRevision.slice(0, 12) : '—'}
              </td>
              <td>{date(op.createdAt)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
function Overview({ scope }: { scope: Scope }) {
  const connection = useResource<Connection>('/connection')
  const recent = useResource<Page<Operation>>(pagePath(scope, 'operations'))
  return (
    <>
      <Heading
        title="Overview"
        description="Engine connection and the latest recorded operations."
        action={
          <button
            onClick={() => {
              connection.refresh()
              recent.refresh()
            }}
            disabled={connection.loading || recent.loading}
          >
            Refresh
          </button>
        }
      />
      <section aria-labelledby="connection-heading">
        <h2 id="connection-heading">Engine connection</h2>
        {connection.error && (
          <Notice error>
            {connection.error}
            {connection.data ? ' Displaying the last observation.' : ''}
          </Notice>
        )}
        {connection.loading && !connection.data && (
          <p role="status">Checking connection…</p>
        )}
        <div className="cards">
          <ObservationCard
            title="API liveness"
            description="Whether the Engine API responded."
            observation={connection.data?.liveness}
          />
          <ObservationCard
            title="Database readiness"
            description="Whether the Engine reported database readiness."
            observation={connection.data?.readiness}
          />
        </div>
      </section>
      <section aria-labelledby="recent-heading">
        <div className="section-heading">
          <h2 id="recent-heading">Recent operations</h2>
          <a href="/operations">View operations</a>
        </div>
        <div className="card">
          <div className="panel-header">
            <div>
              <strong>{scope.repositoryLabel}</strong>
              <small className="block">{scope.projectLabel}</small>
            </div>
            <small>
              {recent.fetchedAt
                ? 'Fetched ' + date(recent.fetchedAt)
                : 'Not yet fetched'}
            </small>
          </div>
          {recent.error && (
            <Notice error>
              {recent.error}
              {recent.data ? ' Displaying the last loaded results.' : ''}
            </Notice>
          )}
          {recent.loading && !recent.data ? (
            <div className="empty" role="status">
              Loading operations…
            </div>
          ) : (
            recent.data && (
              <OperationTable items={recent.data.items.slice(0, 5)} />
            )
          )}
        </div>
      </section>
    </>
  )
}
function Repositories({ scope }: { scope: Scope }) {
  return (
    <>
      <Heading
        title="Repositories"
        description="Repositories explicitly configured for this Console."
      />
      <article className="card repository">
        <div className="section-heading">
          <div>
            <h2>{scope.repositoryLabel}</h2>
            <p>{scope.projectLabel}</p>
          </div>
          <span className="badge active">Configured</span>
        </div>
        <dl>
          <dt>Project ID</dt>
          <dd className="mono">{scope.projectId}</dd>
          <dt>Repository ID</dt>
          <dd className="mono">{scope.repositoryId}</dd>
        </dl>
        <a href="/operations">View repository operations</a>
      </article>
    </>
  )
}
function usePages<T extends { id: string }>(
  scope: Scope,
  resource: 'operations' | 'artifacts' | 'deployments',
) {
  const [data, setData] = useState<Page<T>>({ items: [], nextCursor: null })
  const [loaded, setLoaded] = useState(false)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [fetched, setFetched] = useState('')
  const controller = useRef<AbortController | null>(null)
  const load = useCallback(
    async (cursor?: string) => {
      controller.current?.abort()
      const active = new AbortController()
      controller.current = active
      setLoading(true)
      setError('')
      try {
        const page = await request<Page<T>>(pagePath(scope, resource, cursor), {
          signal: active.signal,
        })
        if (active.signal.aborted) return
        setData((prev) => {
          const merged = cursor
            ? new Map(prev.items.map((item) => [item.id, item]))
            : new Map<string, T>()
          page.items.forEach((item) => merged.set(item.id, item))
          return {
            items: [...merged.values()],
            nextCursor: page.nextCursor === cursor ? null : page.nextCursor,
          }
        })
        setLoaded(true)
        setFetched(new Date().toISOString())
      } catch (err) {
        if (!active.signal.aborted) setError(message(err))
      } finally {
        if (!active.signal.aborted) setLoading(false)
      }
    },
    [scope, resource],
  )
  useEffect(() => {
    void load()
    return () => controller.current?.abort()
  }, [load])
  return { data, loading, loaded, error, fetched, load }
}
function History({ scope, kind }: { scope: Scope; kind?: 'build' | 'deploy' }) {
  const list = usePages<Operation>(scope, 'operations')
  const [filter, setFilter] = useState('all')
  const items = list.data.items.filter(
    (op) =>
      (!kind || op.operationType === kind) &&
      (filter === 'all' || op.status === filter),
  )
  const title =
    kind === 'build'
      ? 'Builds'
      : kind === 'deploy'
        ? 'Deployments'
        : 'Operations'
  const description =
    kind === 'deploy'
      ? 'Recorded deployment operations. This is not live workload or route status.'
      : kind === 'build'
        ? 'Recorded build operations and their outcomes.'
        : 'Inspect the Engine’s recorded operation history.'
  return (
    <>
      <Heading
        title={kind === 'deploy' ? 'Deployment operations' : title}
        description={description}
        action={
          <button onClick={() => void list.load()} disabled={list.loading}>
            Refresh
          </button>
        }
      />
      {kind === 'deploy' && (
        <Notice>
          Choose a verified artifact on the <a href="/artifacts">Artifacts</a>{' '}
          page to submit a deployment.
        </Notice>
      )}
      <div className="card">
        <div className="panel-header">
          <label>
            Status{' '}
            <select value={filter} onChange={(e) => setFilter(e.target.value)}>
              <option value="all">All loaded statuses</option>
              {[
                'queued',
                'running',
                'retry_wait',
                'cancel_requested',
                'needs_reconciliation',
                'succeeded',
                'failed',
                'cancelled',
                'unknown',
              ].map((s) => (
                <option key={s} value={s}>
                  {label(s)}
                </option>
              ))}
            </select>
          </label>
          <small>
            {list.data.items.length} operations loaded. Filters apply to loaded
            pages.
          </small>
        </div>
        {list.error && (
          <Notice error>
            {list.error}
            {list.loaded ? ' Displaying the last loaded results.' : ''}
          </Notice>
        )}
        {list.loading && !list.loaded ? (
          <div className="empty" role="status">
            Loading operations…
          </div>
        ) : (
          list.loaded && <OperationTable items={items} />
        )}
        <div className="panel-footer">
          <small>Fetched {date(list.fetched)}</small>
          {list.data.nextCursor && (
            <button
              disabled={list.loading}
              onClick={() => void list.load(list.data.nextCursor ?? undefined)}
            >
              {list.loading ? 'Loading…' : 'Load more'}
            </button>
          )}
        </div>
      </div>
    </>
  )
}
const activeOperation = (op: Operation) =>
  !['succeeded', 'failed', 'cancelled', 'unknown'].includes(op.status)
function OperationDetail({ scope, id }: { scope: Scope; id: string }) {
  const record = useResource<Operation>(
    scopePath(scope) + '/operations/' + encodeURIComponent(id),
    activeOperation,
  )
  const op = record.data
  return (
    <>
      <a className="back" href="/operations">
        ← Operations
      </a>
      <Heading
        title="Operation details"
        description={id}
        action={
          <button onClick={record.refresh} disabled={record.loading}>
            Refresh
          </button>
        }
      />
      {record.error && (
        <Notice error>
          {record.error}
          {op ? ' Displaying the last record.' : ''}
        </Notice>
      )}
      {record.loading && !op && <p role="status">Loading operation…</p>}
      {op && (
        <article className="card details">
          <div className="section-heading">
            <h2>{label(op.operationType)}</h2>
            <Badge state={op.status} />
          </div>
          {op.status === 'needs_reconciliation' && (
            <Notice>
              The outcome is uncertain. Wait for Engine reconciliation. Do not
              repeat the operation blindly.
            </Notice>
          )}
          {op.status === 'failed' && (
            <Notice error>
              The Engine recorded a failed operation. Detailed failure reporting
              is not enabled yet.
            </Notice>
          )}
          {op.status === 'succeeded' && op.operationType === 'deploy' && (
            <Notice>
              Operation completed. This does not establish current workload or
              route health.
            </Notice>
          )}
          <dl>
            <dt>Operation ID</dt>
            <dd className="mono">{op.id}</dd>
            <dt>Source revision</dt>
            <dd className="mono">{op.sourceRevision ?? '—'}</dd>
            <dt>Attempts</dt>
            <dd>
              {op.attemptCount} / {op.maxAttempts}
            </dd>
            <dt>Created</dt>
            <dd>{date(op.createdAt)}</dd>
            <dt>Updated</dt>
            <dd>{date(op.updatedAt)}</dd>
            <dt>Started</dt>
            <dd>{date(op.startedAt)}</dd>
            <dt>Finished</dt>
            <dd>{date(op.finishedAt)}</dd>
          </dl>
          <small>Fetched {date(record.fetchedAt)}</small>
          {op.operationType==='deploy' && <DeploymentOperationLink scope={scope} id={op.id}/>}
        </article>
      )}
    </>
  )
}
function DeploymentOperationLink({scope,id}: {scope:Scope;id:string}){
  const record=useResource<Page<Deployment>>(scopePath(scope)+'/deployments?limit=1&operationId='+encodeURIComponent(id))
  if(record.loading && !record.data) return <p role="status">Checking deployment record…</p>
  if(record.error) return <p>Deployment record unavailable. <button onClick={record.refresh}>Refresh relation</button></p>
  const d=record.data?.items[0]
  return d ? <p><a href={'/deployments/'+d.id}>View recorded deployment</a></p> : <p>No deployment linked to this operation in the latest observation. <button onClick={record.refresh}>Refresh relation</button></p>
}
function DeploymentHistory({scope}: {scope: Scope}) {
  const list = usePages<Deployment>(scope, 'deployments')
  return <>
    <Heading title="Deployments" description="Persisted workload and ingress observations, not live application health." action={<button onClick={()=>void list.load()} disabled={list.loading}>Refresh records</button>}/>
    <div className="card">
      {list.error && <Notice error>{list.error}{list.loaded ? ' Showing last loaded records.' : ''}</Notice>}
      {list.loading && !list.loaded && <p role="status">Loading deployment records…</p>}
      {list.loaded && list.data.items.length===0 && <p>No recorded deployments in this scope.</p>}
      {list.data.items.map(d=><article key={d.id} className="details">
        <h3><a href={'/deployments/'+d.id}>{d.id}</a></h3>
        <p>Desired: {label(d.desiredState)} · Recorded: {label(d.observedState)}</p>
        <p>Route: {d.route ? label(d.route.observedState) : 'No recorded route'}</p>
      </article>)}
      <div className="panel-footer"><small>Fetched {date(list.fetched)}</small>{list.data.nextCursor && <button disabled={list.loading} onClick={()=>void list.load(list.data.nextCursor ?? undefined)}>Load more records</button>}</div>
    </div>
  </>
}
const pollDeployment = () => true
function DeploymentDetail({scope,id}: {scope: Scope; id:string}) {
  const record=useResource<Deployment>(scopePath(scope)+'/deployments/'+encodeURIComponent(id),pollDeployment)
  const d=record.data
  return <>
    <a className="back" href="/deployments">← Deployments</a>
    <Heading title="Deployment details" description={id} action={<button disabled={record.loading} onClick={record.refresh}>Refresh</button>}/>
    {record.error && <Notice error>{record.error}{d ? ' Showing last recorded snapshot.' : ''}</Notice>}
    {record.loading && !d && <p role="status">Loading deployment…</p>}
    {d && <article className="card details">
      <Notice>Recorded state is not live workload health. Preview links are disabled pending verified HTTPS access policy.</Notice>
      <dl>
        <dt>Desired state</dt><dd>{label(d.desiredState)}</dd>
        <dt>Observed state</dt><dd>{label(d.observedState)}</dd>
        <dt>Artifact</dt><dd className="mono">{d.artifactId ?? '—'}</dd>
        <dt>Last operation</dt><dd>{d.lastOperationId ? <a href={'/operations/'+d.lastOperationId}>{d.lastOperationId}</a> : '—'}</dd>
        <dt>Updated</dt><dd>{date(d.updatedAt)}</dd>
        <dt>Deleted</dt><dd>{date(d.deletedAt ?? undefined)}</dd>
      </dl>
      <h2>Route observation</h2>
      {d.route ? <dl>
        <dt>Hostname</dt><dd className="mono">{d.route.hostname}</dd>
        <dt>Desired state</dt><dd>{label(d.route.desiredState)}</dd>
        <dt>Observed state</dt><dd>{label(d.route.observedState)}</dd>
        <dt>Desired generation</dt><dd>{d.route.desiredGeneration}</dd>
        <dt>Observed generation</dt><dd>{d.route.observedGeneration ?? 'Unknown'}</dd>
        <dt>Last reconciled</dt><dd>{date(d.route.lastReconciledAt ?? undefined)}</dd>
        <dt>Last error</dt><dd>{d.route.lastErrorCode ?? 'None recorded'}</dd>
      </dl> : <p>No recorded route.</p>}
      <small>Fetched {date(record.fetchedAt)}</small>
    </article>}
  </>
}
function Artifacts({
  scope,
  selectArtifact,
}: {
  scope: Scope
  selectArtifact: (id: string) => void
}) {
  const list = usePages<Artifact>(scope, 'artifacts')
  return (
    <>
      <Heading
        title="Artifacts"
        description="Verified OCI artifacts recorded by the Engine."
        action={
          <button onClick={() => void list.load()} disabled={list.loading}>
            Refresh
          </button>
        }
      />
      <div className="card">
        {list.error && (
          <Notice error>
            {list.error}
            {list.loaded ? ' Displaying the last loaded results.' : ''}
          </Notice>
        )}
        {list.loading && !list.loaded ? (
          <div className="empty" role="status">
            Loading artifacts…
          </div>
        ) : (
          list.loaded &&
          (list.data.items.length === 0 ? (
            <div className="empty">
              No verified artifacts in the loaded results.
            </div>
          ) : (
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>OCI digest</th>
                    <th>Build</th>
                    <th>Status</th>
                    <th>Verified</th>
                    <th>Action</th>
                  </tr>
                </thead>
                <tbody>
                  {list.data.items.map((a) => (
                    <tr key={a.id}>
                      <td>
                        <span className="mono digest">{a.contentDigest}</span>
                        <small className="block mono">
                          {a.sourceRevision.slice(0, 12)}
                        </small>
                      </td>
                      <td>
                        <a href={'/operations/' + a.buildOperationId}>
                          View build
                        </a>
                      </td>
                      <td>
                        <Badge state={a.verificationStatus} />
                      </td>
                      <td>{date(a.verifiedAt)}</td>
                      <td>
                        <button onClick={() => selectArtifact(a.id)}>
                          Select deployment
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ))
        )}
        <div className="panel-footer">
          <small>Fetched {date(list.fetched)}</small>
          {list.data.nextCursor && (
            <button
              disabled={list.loading}
              onClick={() => void list.load(list.data.nextCursor ?? undefined)}
            >
              Load more
            </button>
          )}
        </div>
      </div>
    </>
  )
}
function Shell({ session }: { session: Session }) {
  const scopes = useResource<Scope[]>('/repositories')
  const [menuOpen, setMenuOpen] = useState(false)
  const [logoutError, setLogoutError] = useState('')
  const [logoutBusy, setLogoutBusy] = useState(false)
  const scope = scopes.data?.[0]
  const [selectedArtifact, setSelectedArtifact] = useState<string>()
  async function logout() {
    setLogoutBusy(true)
    setLogoutError('')
    try {
      await request<void>('/session', {
        method: 'DELETE',
        headers: { 'X-CSRF-Token': session.csrfToken ?? '' },
      })
      window.location.replace('/login')
    } catch (err) {
      if (err instanceof ApiError && err.status === 401)
        window.location.replace('/login')
      else setLogoutError(message(err))
    } finally {
      setLogoutBusy(false)
    }
  }
  let content: ReactNode
  if (currentPath === '/session')
    content = (
      <>
        <Heading title="Session" description="Current operator access." />
        <article className="card details">
          <dl>
            <dt>Session expires at (last observation)</dt>
            <dd>{date(session.expiresAt)}</dd>
            <dt>Access mode</dt>
            <dd>Local development</dd>
          </dl>
          <button onClick={logout} disabled={logoutBusy}>
            Sign out
          </button>
        </article>
      </>
    )
  else if (!scope)
    content = (
      <>
        <Heading title="Console" description="Configured Engine scope" />
        {scopes.error ? (
          <Notice error>
            {scopes.error} <button onClick={scopes.refresh}>Retry</button>
          </Notice>
        ) : (
          <p role="status">Loading configured repository…</p>
        )}
      </>
    )
  else if (currentPath === '/repositories')
    content = <Repositories scope={scope} />
  else if (currentPath === '/operations') content = <History scope={scope} />
  else if (currentPath.startsWith('/operations/'))
    content = (
      <OperationDetail scope={scope} id={currentPath.split('/')[2] ?? ''} />
    )
  else if (currentPath === '/builds')
    content = <History scope={scope} kind="build" />
  else if (currentPath === '/artifacts')
    content = <Artifacts scope={scope} selectArtifact={setSelectedArtifact} />
  else if (currentPath === '/deployments')
    content = <><DeploymentHistory scope={scope}/><History scope={scope} kind="deploy" /></>
  else if (currentPath.startsWith('/deployments/'))
    content = <DeploymentDetail scope={scope} id={currentPath.split('/')[2] ?? ''} />
  else content = <Overview scope={scope} />
  return (
    <div className="layout">
      <a className="skip" href="#main">
        Skip to content
      </a>
      <aside className="sidebar">
        <div className="sidebar-top">
          <Brand />
          <button
            className="menu-toggle"
            onClick={() => setMenuOpen((v) => !v)}
            aria-expanded={menuOpen}
            aria-controls="main-nav"
          >
            Menu
          </button>
        </div>
        <nav
          id="main-nav"
          aria-label="Console navigation"
          className={menuOpen ? 'open' : ''}
        >
          {routes.map(([path, title]) => (
            <a
              key={path}
              href={path}
              aria-current={
                currentPath === path ||
                (path === '/operations' &&
                  currentPath.startsWith('/operations/'))
                  ? 'page'
                  : undefined
              }
            >
              {title}
            </a>
          ))}
        </nav>
        <div className="sidebar-bottom">
          <span className="dev-label">Local development</span>
          <small>Development workflows</small>
        </div>
      </aside>
      <div className="workspace">
        <header className="topbar">
          <div className="scope-label">
            <small>Repository</small>
            <strong>{scope?.repositoryLabel ?? 'Connecting…'}</strong>
          </div>
          <button onClick={logout} disabled={logoutBusy}>
            {logoutBusy ? 'Signing out…' : 'Sign out'}
          </button>
        </header>
        <main id="main" tabIndex={-1}>
          {logoutError && <Notice error>{logoutError}</Notice>}
          {scope && (
            <Workflows
              scope={scope}
              session={session}
              mode={
                currentPath === '/builds'
                  ? 'build'
                  : currentPath === '/artifacts'
                    ? 'deploy'
                    : undefined
              }
              artifactID={selectedArtifact}
              clearArtifact={() => setSelectedArtifact(undefined)}
            />
          )}
          {content}
        </main>
      </div>
    </div>
  )
}
function App() {
  const [session, setSession] = useState<Session>()
  const [error, setError] = useState('')
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    const controller = new AbortController()
    request<Session>('/session', { signal: controller.signal })
      .then((s) => {
        if (!controller.signal.aborted) setSession(s)
      })
      .catch((err) => {
        if (!controller.signal.aborted) setError(message(err))
      })
    return () => controller.abort()
  }, [attempt])
  useEffect(() => {
    if (!session?.authenticated) return
    const controller = new AbortController()
    let checking = false
    async function checkSession() {
      if (checking || document.visibilityState === 'hidden') return
      checking = true
      try {
        const current = await request<Session>('/session', {
          signal: controller.signal,
        })
        if (!controller.signal.aborted) setSession(current)
      } catch {
        if (!controller.signal.aborted)
          setSession((previous) =>
            previous?.expiresAt && Date.parse(previous.expiresAt) <= Date.now()
              ? { authenticated: false }
              : previous,
          )
      } finally {
        checking = false
      }
    }
    const timer = window.setInterval(() => void checkSession(), 60_000)
    const onVisible = () => {
      if (document.visibilityState === 'visible') void checkSession()
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      controller.abort()
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [session?.authenticated])
  if (error)
    return (
      <main className="boot">
        <Brand />
        <Notice error>{error}</Notice>
        <button
          onClick={() => {
            setError('')
            setAttempt((n) => n + 1)
          }}
        >
          Retry
        </button>
      </main>
    )
  if (!session)
    return (
      <main className="boot">
        <Brand />
        <p role="status">Checking session…</p>
      </main>
    )
  if (!session.authenticated)
    return (
      <Login
        onLogin={(s) => {
          setSession(s)
          if (currentPath === '/login') window.location.replace('/overview')
        }}
      />
    )
  return <Shell session={session} />
}
createRoot(document.getElementById('root')!).render(<App />)
