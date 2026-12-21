// Deterministic HTTP fixture for Console browser acceptance only.
// It is not the Engine and must not be used as a deployment acceptance test.
import http from 'node:http'
import {randomUUID} from 'node:crypto'
const submitted = new Map()
const projectId = '10000000-0000-4000-8000-000000000001'
const repositoryId = '20000000-0000-4000-8000-000000000001'
const buildId = '30000000-0000-4000-8000-000000000001'
const deployId = '30000000-0000-4000-8000-000000000002'
const revision = 'a'.repeat(40)
const base = { projectId, repositoryId, attemptCount: 1, maxAttempts: 3, createdAt: '2026-12-21T07:00:00Z', updatedAt: '2026-12-21T07:00:00Z' }
const build = { ...base, id: buildId, operationType: 'build', status: 'succeeded', sourceRevision: revision }
const deploy = { ...base, id: deployId, operationType: 'deploy', status: 'needs_reconciliation', errorSummary: 'FIXTURE-private-summary' }
const artifact = { id: '40000000-0000-4000-8000-000000000001', projectId, repositoryId, buildOperationId: buildId, sourceRevision: revision, artifactKind: 'oci_image', contentDigest: 'sha256:'+ 'b'.repeat(64), verificationStatus: 'verified', verifiedAt: base.createdAt, createdAt: base.createdAt }
const deployment = {id:'50000000-0000-4000-8000-000000000001',projectId,repositoryId,artifactId:artifact.id,lastOperationId:deployId,environment:'preview',desiredState:'active',observedState:'needs_reconciliation',createdAt:base.createdAt,updatedAt:base.updatedAt,deletedAt:null,route:{id:'60000000-0000-4000-8000-000000000001',hostname:'fixture.example.invalid',desiredState:'active',observedState:'pending',desiredGeneration:'9007199254740993',observedGeneration:'9007199254740992',lastReconciledAt:null,lastErrorCode:null,linkEligible:false}}
const prefix = '/v1/projects/'+projectId+'/repositories/'+repositoryId
const server = http.createServer(async (req,res) => {
  const url = new URL(req.url,'http://127.0.0.1')
  function send(status,data) { res.writeHead(status,{'Content-Type':'application/json'}); res.end(JSON.stringify(data)) }
  if (url.pathname === '/health/live') return send(200,{status:'ok'})
  if (url.pathname === '/health/ready') return send(503,{status:'unavailable'})
  if (req.headers.authorization !== 'Bearer '+process.env.NEXVARIN_API_TOKEN) return send(401,{detail:'fixture rejected'})
  if (req.method === 'POST' && url.pathname === prefix+'/operations') {
    const chunks=[]; for await (const chunk of req) chunks.push(chunk)
    const body=Buffer.concat(chunks).toString()
    const intent=JSON.parse(body), key=req.headers['idempotency-key']
    const prior=submitted.get(key)
    if (prior && prior.body!==body) return send(409,{})
    const op=prior?.op ?? {...base,id:randomUUID(),operationType:intent.operationType,status:'queued',sourceRevision:intent.sourceRevision}
    submitted.set(key,{body,op});res.setHeader('Idempotency-Replayed',prior?'true':'false')
    return send(prior?200:202,op)
  }
  if (req.method !== 'GET') return send(405,{})
  for (const {op} of submitted.values()) if (url.pathname === '/v1/operations/'+op.id) return send(200,op)
  if (url.pathname === prefix+'/operations') return send(200,url.searchParams.get('cursor') === 'fixture-next' ? { items:[build],nextCursor:null } : { items:[deploy],nextCursor:'fixture-next' })
  if (url.pathname === prefix+'/artifacts/'+artifact.id) return send(200,artifact)
  if (url.pathname === prefix+'/deployments') return send(200,{items:!url.searchParams.has("operationId")||url.searchParams.get("operationId")===deployment.lastOperationId?[deployment]:[],nextCursor:null})
  if (url.pathname === prefix+'/deployments/'+deployment.id) return send(200,deployment)
  if (url.pathname === prefix+'/artifacts') return send(200,{items:[artifact],nextCursor:null})
  if (url.pathname === '/v1/operations/'+buildId) return send(200,build)
  if (url.pathname === '/v1/operations/'+deployId) return send(200,deploy)
  return send(404,{})
})
server.listen(4181,'127.0.0.1')
