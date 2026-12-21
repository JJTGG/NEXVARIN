export const apiPrefix = '/console/api/v1'

export type Scope = {
  projectId: string
  repositoryId: string
  projectLabel: string
  repositoryLabel: string
}
export type Session = {
  authenticated: boolean
  expiresAt?: string
  csrfToken?: string
}
export type Observation = {
  state: 'ok' | 'unavailable' | 'unknown'
  checkedAt: string
}
export type Connection = { liveness: Observation; readiness: Observation }
export type Operation = {
  id: string
  projectId: string
  repositoryId: string
  operationType: string
  status: string
  sourceRevision?: string
  parentOperationId?: string
  attemptCount: number
  maxAttempts: number
  createdAt: string
  updatedAt: string
  startedAt?: string
  finishedAt?: string
}
export type Artifact = {
  id: string
  projectId: string
  repositoryId: string
  buildOperationId: string
  sourceRevision: string
  artifactKind: 'oci_image'
  contentDigest: string
  verificationStatus: 'verified'
  verifiedAt: string
  createdAt: string
}
export type Page<T> = { items: T[]; nextCursor: string | null }

export class ApiError extends Error {
  constructor(
    public status: number,
    message: string,
  ) {
    super(message)
  }
}

export async function request<T>(
  route: string,
  options: RequestInit = {},
): Promise<T> {
  let response: Response
  try {
    response = await fetch(apiPrefix + route, {
      ...options,
      credentials: 'same-origin',
      cache: 'no-store',
      redirect: 'error',
      headers: { Accept: 'application/json', ...options.headers },
    })
  } catch (error) {
    if (error instanceof DOMException && error.name === 'AbortError')
      throw error
    throw new ApiError(0, 'Connection lost. Check the Console and try again.')
  }
  if (!response.ok) {
    if (response.status === 401 && route !== '/session') {
      window.location.replace('/login')
      throw new ApiError(401, 'Your session has expired.')
    }
    const messages: Record<number, string> = {
      400: 'The request is invalid.',
      401: 'Invalid operator credentials.',
      403: 'Request verification failed.',
      404: 'Resource not found or unavailable in this scope.',
      422: 'The request could not be validated.',
      429: 'Too many requests. Please wait and try again.',
      503: 'The Engine response is unavailable or invalid.',
    }
    throw new ApiError(
      response.status,
      messages[response.status] ?? 'The request could not be completed.',
    )
  }
  if (response.status === 204) return undefined as T
  if (!response.headers.get('content-type')?.startsWith('application/json')) {
    throw new ApiError(0, 'Unexpected Console response.')
  }
  return (await response.json()) as T
}
export const scopePath = (scope: Scope) =>
  '/projects/' +
  encodeURIComponent(scope.projectId) +
  '/repositories/' +
  encodeURIComponent(scope.repositoryId)
export function pagePath(
  scope: Scope,
  resource: 'operations' | 'artifacts' | 'deployments',
  cursor?: string,
) {
  const query = new URLSearchParams({ limit: '20' })
  if (cursor) query.set('cursor', cursor)
  return scopePath(scope) + '/' + resource + '?' + query.toString()
}

export type Intent =
  | { operationType: 'build'; sourceRevision: string }
  | { operationType: 'deploy'; artifactId: string; applicationPort: number }

export const isUUID = (v: unknown): v is string =>
  typeof v === 'string' &&
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(v)
export const isRevision = (v: unknown): v is string =>
  typeof v === 'string' && /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/.test(v)
export class SubmissionError extends Error {
  constructor(
    message: string,
    public retryAfter = 0,
  ) {
    super(message)
  }
}
export async function submitIntent(
  scope: Scope,
  session: Session,
  intent: Intent,
  key: string,
): Promise<Operation> {
  let response: Response
  try {
    response = await fetch(apiPrefix + scopePath(scope) + '/operations', {
      method: 'POST',
      credentials: 'same-origin',
      cache: 'no-store',
      redirect: 'error',
      headers: {
        'Content-Type': 'application/json',
        Accept: 'application/json',
        'X-CSRF-Token': session.csrfToken ?? '',
        'Idempotency-Key': key,
      },
      body: JSON.stringify(intent),
      signal: AbortSignal.timeout(20_000),
    })
  } catch {
    throw new SubmissionError(
      'Acceptance is unknown. Recover using the same intent.',
    )
  }
  if (response.status === 401) {
    window.location.replace('/login')
    throw new SubmissionError('Sign in again to recover the same intent.')
  }
  if (response.status === 429) {
    const raw = response.headers.get('Retry-After') ?? ''
    const seconds = /^\d+$/.test(raw)
      ? Math.min(60, Math.max(1, Number(raw)))
      : 5
    throw new SubmissionError(
      'Rate limited. Wait before recovering the same intent.',
      seconds,
    )
  }
  if (!response.ok) {
    const messages: Record<number, string> = {
      400: 'Invalid submission.',
      403: 'Request verification failed. Sign in again if necessary.',
      404: 'Resource not found or unavailable in this scope.',
      409: 'Intent conflicts or the scope is inactive.',
      413: 'Request too large.',
      422: 'Engine or Console rejected the intent.',
    }
    throw new SubmissionError(
      messages[response.status] ??
        'Acceptance is unknown. Recover using the same intent.',
    )
  }
  try {
    const replayed = response.headers.get('Idempotency-Replayed')
    if (
      !(
        (response.status === 202 && replayed === 'false') ||
        (response.status === 200 && replayed === 'true')
      ) ||
      !response.headers.get('Content-Type')?.startsWith('application/json')
    )
      throw new Error()
    const op = (await response.json()) as Operation
    if (
      !isUUID(op.id) ||
      op.projectId !== scope.projectId ||
      op.repositoryId !== scope.repositoryId ||
      op.operationType !== intent.operationType ||
      (intent.operationType === 'build' &&
        op.sourceRevision !== intent.sourceRevision) ||
      typeof op.status !== 'string' ||
      !Number.isInteger(op.attemptCount) ||
      !Number.isInteger(op.maxAttempts) ||
      !Number.isFinite(Date.parse(op.createdAt)) ||
      !Number.isFinite(Date.parse(op.updatedAt))
    )
      throw new Error()
    return op
  } catch {
    throw new SubmissionError(
      'Invalid acceptance response. Recover using the same intent.',
    )
  }
}


export type Deployment = {
  id: string; projectId: string; repositoryId: string; artifactId: string | null;
  lastOperationId: string | null; environment: string; desiredState: string;
  observedState: string; createdAt: string; updatedAt: string; deletedAt: string | null;
  route: null | {id: string; hostname: string; desiredState: string; observedState: string;
    desiredGeneration: string; observedGeneration: string | null; lastReconciledAt: string | null;
    lastErrorCode: string | null; linkEligible: boolean}
}
