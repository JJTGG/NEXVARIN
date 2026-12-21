import { useEffect, useRef, useState } from 'react'
import type { FormEvent } from 'react'
import {
  isUUID,
  isRevision,
  request,
  scopePath,
  submitIntent,
  SubmissionError,
} from './api'
import type { Artifact, Intent, Scope, Session } from './api'

const storageKey = 'nexvarin.unresolved-intent.v1'
type Receipt = {
  key: string
  projectId: string
  repositoryId: string
  intent: Intent
  createdAt: string
  retryAt?: number
}
function validIntent(v: Intent): boolean {
  if (!v || typeof v !== 'object') return false
  if (v.operationType === 'build')
    return Object.keys(v).length === 2 && isRevision(v.sourceRevision)
  return (
    v.operationType === 'deploy' &&
    Object.keys(v).length === 3 &&
    isUUID(v.artifactId) &&
    Number.isInteger(v.applicationPort) &&
    v.applicationPort >= 1 &&
    v.applicationPort <= 65535
  )
}
function readReceipt(): Receipt | null {
  const raw = sessionStorage.getItem(storageKey)
  if (!raw) return null
  if (raw.length > 2048) throw new Error('Invalid stored intent')
  const r = JSON.parse(raw) as Receipt
  if (
    !r ||
    !/^[0-9a-f]{64}$/.test(r.key) ||
    !isUUID(r.projectId) ||
    !isUUID(r.repositoryId) ||
    !validIntent(r.intent) ||
    !Number.isFinite(Date.parse(r.createdAt)) ||
    (r.retryAt !== undefined && (!Number.isFinite(r.retryAt) || r.retryAt < 0))
  )
    throw new Error('Invalid stored intent')
  return r
}
function store(r: Receipt) {
  sessionStorage.setItem(storageKey, JSON.stringify(r))
}
function describe(intent: Intent) {
  return intent.operationType === 'build'
    ? 'Build revision ' + intent.sourceRevision
    : 'Deploy artifact ' +
        intent.artifactId +
        ' on port ' +
        intent.applicationPort
}

export function Workflows({
  scope,
  session,
  mode,
  artifactID,
  clearArtifact,
}: {
  scope: Scope
  session: Session
  mode: 'build' | 'deploy' | undefined
  artifactID?: string
  clearArtifact: () => void
}) {
  const [receipt, setReceipt] = useState<Receipt | null>(null)
  const [storageError, setStorageError] = useState('')
  const [ready, setReady] = useState(false)
  const [busy, setBusy] = useState(false)
  const lock = useRef(false)
  const [error, setError] = useState('')
  const [revision, setRevision] = useState('')
  const [port, setPort] = useState('')
  const [artifact, setArtifact] = useState<Artifact>()
  const [eligibility, setEligibility] = useState('')
  const [review, setReview] = useState<Intent>()
  const [cooldown, setCooldown] = useState(0)
  useEffect(() => {
    try {
      setReceipt(readReceipt())
    } catch {
      setStorageError(
        'Stored intent is unreadable or browser storage is unavailable. Inspect operations before explicitly clearing it.',
      )
    }
    setReady(true)
  }, [])
  useEffect(() => {
    setArtifact(undefined)
    setReview(undefined)
    setEligibility('')
    setPort('')
    if (!artifactID) return
    const ac = new AbortController()
    setEligibility('Checking verified artifact and associated build…')
    request<Artifact>(
      scopePath(scope) +
        '/artifacts/' +
        encodeURIComponent(artifactID) +
        '/deployment-eligibility',
      { signal: ac.signal },
    )
      .then((a) => {
        if (!ac.signal.aborted) {
          if (
            a.id !== artifactID ||
            a.projectId !== scope.projectId ||
            a.repositoryId !== scope.repositoryId ||
            a.verificationStatus !== 'verified' ||
            a.artifactKind !== 'oci_image' ||
            !isRevision(a.sourceRevision) ||
            !/^sha256:[0-9a-f]{64}$/.test(a.contentDigest)
          )
            throw new Error()
          setArtifact(a)
          setEligibility('')
        }
      })
      .catch(() => {
        if (!ac.signal.aborted)
          setEligibility(
            'Artifact eligibility could not be established. Refresh the artifact list and try again.',
          )
      })
    return () => ac.abort()
  }, [scope, artifactID])
  useEffect(() => {
    if (!receipt?.retryAt) {
      setCooldown(0)
      return
    }
    const update = () =>
      setCooldown(
        Math.max(0, Math.ceil((receipt.retryAt! - Date.now()) / 1000)),
      )
    update()
    const timer = window.setInterval(update, 1000)
    return () => window.clearInterval(timer)
  }, [receipt?.retryAt])
  const sameScope =
    receipt?.projectId === scope.projectId &&
    receipt.repositoryId === scope.repositoryId
  async function send(r: Receipt) {
    if (lock.current) return
    lock.current = true
    setBusy(true)
    setError('')
    try {
      const result = await submitIntent(scope, session, r.intent, r.key)
      // Acceptance confirmed. Clear only after valid scope/type/id response.
      try {
        sessionStorage.removeItem(storageKey)
      } catch {
        /* recoverable same-key receipt may remain */
      }
      window.location.assign('/operations/' + result.id)
    } catch (e) {
      if (e instanceof SubmissionError && e.retryAfter) {
        const next = { ...r, retryAt: Date.now() + e.retryAfter * 1000 }
        try {
          store(next)
          setReceipt(next)
        } catch {
          setStorageError(
            'Browser storage is unavailable. Do not create a new key.',
          )
        }
      }
      setError(
        e instanceof SubmissionError
          ? e.message
          : 'Acceptance unknown. Recover the same intent.',
      )
    } finally {
      lock.current = false
      setBusy(false)
    }
  }
  function confirmIntent() {
    if (
      !review ||
      !ready ||
      receipt ||
      storageError ||
      lock.current ||
      (review.operationType === 'deploy' &&
        (review.artifactId !== artifactID || artifact?.id !== artifactID))
    )
      return
    try {
      // Read again just before writing; never overwrite an unresolved receipt.
      const existing = readReceipt()
      if (existing) {
        setReceipt(existing)
        return
      }
      const key = Array.from(crypto.getRandomValues(new Uint8Array(32)), (n) =>
        n.toString(16).padStart(2, '0'),
      ).join('')
      const r = {
        key,
        projectId: scope.projectId,
        repositoryId: scope.repositoryId,
        intent: review,
        createdAt: new Date().toISOString(),
      }
      store(r)
      setReceipt(r)
      setReview(undefined)
      void send(r)
    } catch {
      setStorageError(
        'Cannot persist intent before submission. No new request was sent.',
      )
    }
  }
  function abandon() {
    if (
      lock.current ||
      !window.confirm(
        'Abandon the stored receipt? This does not cancel an accepted operation. Inspect operation history before creating a new intent.',
      )
    )
      return
    try {
      sessionStorage.removeItem(storageKey)
      setReceipt(null)
      setStorageError('')
      setError('')
      setReview(undefined)
    } catch {
      setStorageError('Cannot clear stored intent.')
    }
  }
  function prepare(e: FormEvent) {
    e.preventDefault()
    if (mode === 'build' && isRevision(revision)) {
      setReview({ operationType: 'build', sourceRevision: revision })
      return
    }
    if (
      mode === 'deploy' &&
      artifact &&
      artifact.id === artifactID &&
      /^[0-9]+$/.test(port) &&
      Number(port) >= 1 &&
      Number(port) <= 65535
    )
      setReview({
        operationType: 'deploy',
        artifactId: artifact.id,
        applicationPort: Number(port),
      })
  }
  if (!ready) return null
  if (storageError || receipt)
    return (
      <section className="card details workflow" aria-label="Unresolved intent">
        <h2>Unresolved intent</h2>
        <p role="alert">
          {storageError ||
            error ||
            'Acceptance has not been confirmed. Do not create a different key for this intent.'}
        </p>
        {receipt && (
          <>
            <p className="mono">{describe(receipt.intent)}</p>
            <small>Stored {new Date(receipt.createdAt).toLocaleString()}</small>
            {!sameScope && (
              <p>
                Stored intent belongs to a different configured scope. Recovery
                is blocked.
              </p>
            )}
          </>
        )}
        <div className="workflow-actions">
          {receipt && sameScope && !storageError && (
            <button
              className="primary"
              disabled={busy || cooldown > 0}
              onClick={() => void send(receipt)}
            >
              {busy
                ? 'Submitting…'
                : cooldown
                  ? 'Wait ' + cooldown + 's'
                  : 'Recover same intent'}
            </button>
          )}
          <a href="/operations">Inspect operations</a>
          <button disabled={busy} onClick={abandon}>
            Abandon receipt
          </button>
        </div>
      </section>
    )
  if (!mode) return null
  if (mode === 'deploy' && !artifactID) return null
  return (
    <section
      className="card details workflow"
      aria-label={mode === 'build' ? 'New build' : 'Deploy verified artifact'}
    >
      <h2>{mode === 'build' ? 'New build' : 'Deploy verified artifact'}</h2>
      {mode === 'deploy' && eligibility && <p role="status">{eligibility}</p>}
      {mode === 'deploy' && artifact && (
        <dl>
          <dt>Artifact</dt>
          <dd className="mono">{artifact.id}</dd>
          <dt>Digest</dt>
          <dd className="mono">{artifact.contentDigest}</dd>
          <dt>Revision</dt>
          <dd className="mono">{artifact.sourceRevision}</dd>
        </dl>
      )}
      {review ? (
        <div className="review" role="group" aria-label="Confirm operation">
          <h3>
            Confirm {review.operationType === 'build' ? 'build' : 'deployment'}
          </h3>
          <p>Repository: {scope.repositoryLabel}</p>
          <p className="mono">{describe(review)}</p>
          <p>
            Review existing operations if you lost an earlier submission
            receipt. Confirmation creates one new intent.
          </p>
          <div className="workflow-actions">
            <button className="primary" onClick={confirmIntent}>
              Confirm{' '}
              {review.operationType === 'build' ? 'build' : 'deployment'}
            </button>
            <button onClick={() => setReview(undefined)}>Edit</button>
          </div>
        </div>
      ) : (
        <form onSubmit={prepare}>
          {mode === 'build' ? (
            <label>
              Full commit revision
              <input
                required
                value={revision}
                onChange={(e) => setRevision(e.target.value)}
                pattern="[0-9a-f]{40}|[0-9a-f]{64}"
                maxLength={64}
                placeholder="40 or 64 lowercase hex characters"
              />
            </label>
          ) : (
            artifact && (
              <label>
                Application port
                <input
                  required
                  type="number"
                  min={1}
                  max={65535}
                  step={1}
                  value={port}
                  onChange={(e) => setPort(e.target.value)}
                />
              </label>
            )
          )}
          <div className="workflow-actions">
            <button
              className="primary"
              disabled={
                mode === 'build'
                  ? !isRevision(revision)
                  : !artifact ||
                    !/^[0-9]+$/.test(port) ||
                    Number(port) < 1 ||
                    Number(port) > 65535
              }
            >
              Review {mode === 'build' ? 'build' : 'deployment'}
            </button>
            {mode === 'deploy' && (
              <button type="button" onClick={clearArtifact}>
                Close
              </button>
            )}
          </div>
        </form>
      )}
    </section>
  )
}
