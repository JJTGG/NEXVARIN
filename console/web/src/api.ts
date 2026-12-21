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
  resource: 'operations' | 'artifacts',
  cursor?: string,
) {
  const query = new URLSearchParams({ limit: '20' })
  if (cursor) query.set('cursor', cursor)
  return scopePath(scope) + '/' + resource + '?' + query.toString()
}
