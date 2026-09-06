package manifest

// The GraphQL documents this client sends.
//
// They live in one exported table rather than inline in each helper for one
// reason: a document is only correct if the SCHEMA says so, and a document
// buried in a method body is one nothing can check. `test/sdkcontract` parses
// every document below against the real published schema, so a field this SDK
// asks for that the schema does not publish is a build-gate failure rather
// than a runtime error an integrator discovers.
//
// That check exists because its absence was a real defect: the first cut of
// this SDK asked for `evidence { complete }`, which the schema does not have --
// and every hermetic test passed, because a fake server that echoes canned JSON
// never parses the query it was sent. The end-to-end acceptance caught it.

const (
	// documentTasks lists tasks. Method: task/list.
	documentTasks = `query Tasks($repository:String!,$limit:Int,$cursor:String,$allowIncomplete:Boolean){
  tasks(repository:$repository,limit:$limit,cursor:$cursor,allowIncomplete:$allowIncomplete){
    nextCursor
    tasks{ id title status statusCategory assignee }
    evidence{ generationId completeness authoritative }
  }
}`

	// documentTask reads one task. Method: task/get.
	documentTask = `query Task($repository:String!,$task:String!,$allowIncomplete:Boolean){
  task(repository:$repository,task:$task,allowIncomplete:$allowIncomplete){
    found
    task{ task{ id title status statusCategory assignee } frontier }
    evidence{ generationId completeness authoritative }
  }
}`

	// documentSearch runs a full-text search. Method: task/search.
	documentSearch = `query Search($repository:String!,$text:String!,$limit:Int,$cursor:String,$allowIncomplete:Boolean){
  search(repository:$repository,text:$text,limit:$limit,cursor:$cursor,allowIncomplete:$allowIncomplete){
    nextCursor
    terms
    hits{ score snippet task{ id title status } }
    evidence{ generationId completeness authoritative }
  }
}`

	// documentCommentsRead reads one task's comments. Method: task/get --
	// reading a task's comments is reading the task, and the contract says so,
	// which is why it shares a method with documentTask and cannot share a
	// table entry with it.
	documentCommentsRead = `query Comments($repository:String!,$task:String!,$limit:Int,$allowIncomplete:Boolean){
  comments(repository:$repository,task:$task,limit:$limit,allowIncomplete:$allowIncomplete){
    comments{ id body author createdAt deleted }
    evidence{ generationId completeness authoritative }
  }
}`

	// documentProjects lists projects. Method: project/list.
	documentProjects = `query Projects($repository:String!,$limit:Int,$allowIncomplete:Boolean){
  projects(repository:$repository,limit:$limit,allowIncomplete:$allowIncomplete){
    projects{ coordinate id name status health }
    evidence{ generationId completeness authoritative }
  }
}`

	// DocumentPrepareMutation asks for the unsigned command one write needs.
	DocumentPrepareMutation = `mutation Prepare($repository:String!,$method:String!,$params:JSON!){
  prepareMutation(repository:$repository,method:$method,params:$params){
    method
    repository
    unsignedEvent
    unsignedEventDigest
    preparationToken
    expiresAt
  }
}`

	// DocumentSubmitSignedMutation forwards the caller's signed bytes.
	DocumentSubmitSignedMutation = `mutation Submit($repository:String!,$preparationToken:String!,$signedEvent:JSON!){
  submitSignedMutation(repository:$repository,preparationToken:$preparationToken,signedEvent:$signedEvent){
    method
    repository
    publishedEventId
    accepted
  }
}`
)

// Documents returns every read document this client sends, keyed by the
// registry method it exercises.
//
// The comment document is deliberately absent: it shares task/get with the
// task document, and a map keyed by method cannot hold both. AllDocuments
// returns the complete set for validation.
func Documents() map[string]string {
	return map[string]string{
		MethodTaskList:    documentTasks,
		MethodTaskGet:     documentTask,
		MethodTaskSearch:  documentSearch,
		MethodProjectList: documentProjects,
	}
}

// AllDocuments returns every document this client can send, named for a test
// failure to be legible. It is the input to the schema validation in
// test/sdkcontract.
func AllDocuments() map[string]string {
	out := map[string]string{
		"tasks":                documentTasks,
		"task":                 documentTask,
		"search":               documentSearch,
		"comments":             documentCommentsRead,
		"projects":             documentProjects,
		"prepareMutation":      DocumentPrepareMutation,
		"submitSignedMutation": DocumentSubmitSignedMutation,
	}
	return out
}
