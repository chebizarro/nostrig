import { Method } from './contract.gen.js'

/**
 * The GraphQL documents this client sends.
 *
 * They are BYTE-IDENTICAL to the Go SDK's, and that is a checked property, not a
 * convention: `contract-corpus.test.ts` holds every document below against the
 * copy the certified corpus carries. It matters because the Go side is what
 * validates these documents against the published SDL -- `test/sdkcontract`
 * parses each one against the real schema, so a field this SDK asks for that the
 * schema does not publish is a build-gate failure there.
 *
 * That is how this package gets SDL validation without shipping a GraphQL parser
 * to do it: identical bytes, validated once, on the side that owns the schema.
 */

/** Lists tasks. Method: task/list. */
export const documentTasks = `query Tasks($repository:String!,$limit:Int,$cursor:String,$allowIncomplete:Boolean){
  tasks(repository:$repository,limit:$limit,cursor:$cursor,allowIncomplete:$allowIncomplete){
    nextCursor
    tasks{ id title status statusCategory assignee }
    evidence{ generationId completeness authoritative }
  }
}`

/** Reads one task. Method: task/get. */
export const documentTask = `query Task($repository:String!,$task:String!,$allowIncomplete:Boolean){
  task(repository:$repository,task:$task,allowIncomplete:$allowIncomplete){
    found
    task{ task{ id title status statusCategory assignee } frontier }
    evidence{ generationId completeness authoritative }
  }
}`

/** Runs a full-text search. Method: task/search. */
export const documentSearch = `query Search($repository:String!,$text:String!,$limit:Int,$cursor:String,$allowIncomplete:Boolean){
  search(repository:$repository,text:$text,limit:$limit,cursor:$cursor,allowIncomplete:$allowIncomplete){
    nextCursor
    terms
    hits{ score snippet task{ id title status } }
    evidence{ generationId completeness authoritative }
  }
}`

/** Reads one task's comments. Method: task/get -- reading a task's comments is
 * reading the task, and the contract says so, which is why it shares a method
 * with documentTask and cannot share a table entry with it. */
export const documentCommentsRead = `query Comments($repository:String!,$task:String!,$limit:Int,$allowIncomplete:Boolean){
  comments(repository:$repository,task:$task,limit:$limit,allowIncomplete:$allowIncomplete){
    comments{ id body author createdAt deleted }
    evidence{ generationId completeness authoritative }
  }
}`

/** Lists projects. Method: project/list. */
export const documentProjects = `query Projects($repository:String!,$limit:Int,$allowIncomplete:Boolean){
  projects(repository:$repository,limit:$limit,allowIncomplete:$allowIncomplete){
    projects{ coordinate id name status health }
    evidence{ generationId completeness authoritative }
  }
}`

/** Lists initiatives. Method: initiative/list. It is a separate document from
 * documentProjects because it is a separate METHOD, and the fast-fail scope
 * check is per method. */
export const documentInitiatives = `query Initiatives($repository:String!,$team:String,$limit:Int,$allowIncomplete:Boolean){
  initiatives(repository:$repository,team:$team,limit:$limit,allowIncomplete:$allowIncomplete){
    projects{ coordinate id name status health variant }
    evidence{ generationId completeness authoritative }
  }
}`

/** Lists one project's health updates. Method: project/health-list. */
export const documentProjectHealth = `query ProjectHealth($repository:String!,$project:String!,$limit:Int,$allowIncomplete:Boolean){
  projectHealth(repository:$repository,project:$project,limit:$limit,allowIncomplete:$allowIncomplete){
    project
    updates{ eventId author recordedAt health narrative disposition completeness }
    evidence{ generationId completeness authoritative }
  }
}`

/** Computes one project's progress. Method: project/rollup. */
export const documentProjectRollup = `query ProjectRollup($repository:String!,$project:String!,$allowIncomplete:Boolean){
  projectRollup(repository:$repository,project:$project,allowIncomplete:$allowIncomplete){
    rollup{
      coordinate
      policy{ includeTasks subprojects }
      tasks{ totalCount completedCount progressPpm }
      subprojects{ totalCount completedCount progressPpm }
      proof{ generation completeness authoritative }
    }
    evidence{ generationId completeness authoritative }
  }
}`

/** Lists a repository's roadmap. Method: roadmap/list. */
export const documentRoadmap = `query Roadmap($repository:String!,$team:String,$includeRollup:Boolean,$limit:Int,$allowIncomplete:Boolean){
  roadmap(repository:$repository,team:$team,includeRollup:$includeRollup,limit:$limit,allowIncomplete:$allowIncomplete){
    repository
    entries{ scope coordinate variant name status health roadmapRank taskProgressPpm }
    proof{ generation completeness authoritative }
    evidence{ generationId completeness authoritative }
  }
}`

/** Lists the authenticated principal's own notifications. Method: inbox/list.
 *
 * It asks for no owner argument. The owner is the principal this request
 * authenticated as, resolved by the coordinator; naming one here could only
 * ever name the same principal or be refused. */
export const documentInbox = `query Inbox($repository:String!,$afterCursor:String,$includeRead:Boolean,$limit:Int,$allowIncomplete:Boolean){
  inbox(repository:$repository,afterCursor:$afterCursor,includeRead:$includeRead,limit:$limit,allowIncomplete:$allowIncomplete){
    owner
    evaluatedAt
    complete
    nextCursor
    entries{ idempotencyKey rule channel subjectType subject occurredAt presentation cursor readAt stateEventId }
    evidence{ generationId completeness authoritative }
  }
}`

/** Reads the preference document governing the authenticated principal.
 * Method: notify-prefs/get. */
export const documentNotificationPreferences = `query NotificationPreferences($repository:String!,$allowIncomplete:Boolean){
  notificationPreferences(repository:$repository,allowIncomplete:$allowIncomplete){
    owner
    found
    preferences{ owner default digest eventId createdAt completeness preferences }
    evidence{ generationId completeness authoritative }
  }
}`

/** Asks for the unsigned command one write needs. */
export const DOCUMENT_PREPARE_MUTATION = `mutation Prepare($repository:String!,$method:String!,$params:JSON!){
  prepareMutation(repository:$repository,method:$method,params:$params){
    method
    repository
    unsignedEvent
    unsignedEventDigest
    preparationToken
    expiresAt
  }
}`

/** Forwards the caller's signed bytes. */
export const DOCUMENT_SUBMIT_SIGNED_MUTATION = `mutation Submit($repository:String!,$preparationToken:String!,$signedEvent:JSON!){
  submitSignedMutation(repository:$repository,preparationToken:$preparationToken,signedEvent:$signedEvent){
    method
    repository
    publishedEventId
    accepted
  }
}`

/**
 * Every read document this client sends, keyed by the registry method it
 * exercises.
 *
 * The comment document is deliberately absent: it shares task/get with the task
 * document, and a map keyed by method cannot hold both. `allDocuments` returns
 * the complete set for validation.
 */
export const documents: Readonly<Record<string, string>> = {
  [Method.TaskList]: documentTasks,
  [Method.TaskGet]: documentTask,
  [Method.TaskSearch]: documentSearch,
  [Method.ProjectList]: documentProjects,
  [Method.InitiativeList]: documentInitiatives,
  [Method.ProjectHealthList]: documentProjectHealth,
  [Method.ProjectRollup]: documentProjectRollup,
  [Method.RoadmapList]: documentRoadmap,
  [Method.InboxList]: documentInbox,
  [Method.NotifyPrefsGet]: documentNotificationPreferences,
}

/**
 * Every document this client can send, named so a test failure is legible. It is
 * the input to the byte-identity check against the certified corpus.
 */
export const allDocuments: Readonly<Record<string, string>> = {
  tasks: documentTasks,
  task: documentTask,
  search: documentSearch,
  comments: documentCommentsRead,
  projects: documentProjects,
  initiatives: documentInitiatives,
  projectHealth: documentProjectHealth,
  projectRollup: documentProjectRollup,
  roadmap: documentRoadmap,
  inbox: documentInbox,
  notificationPreferences: documentNotificationPreferences,
  prepareMutation: DOCUMENT_PREPARE_MUTATION,
  submitSignedMutation: DOCUMENT_SUBMIT_SIGNED_MUTATION,
}
