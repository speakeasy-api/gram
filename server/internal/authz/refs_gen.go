// Code generated from registry.Definitions by authzgen. DO NOT EDIT.
// Regenerate with `mise run gen:authz`.

package authz

// Typed requests, one ref per resource kind and one method per permission.
// A handler writes e.Require(ctx, authz.MCPServer(id, project).Write()), with
// id and project built by the id types in ids_gen.go.
// Kinds whose requests need hand-built dimensions are listed at the end.

// OrgRef names one org resource for a request.
type OrgRef struct {
	id OrgID
}

// Org names the org resource id.
func Org(id OrgID) OrgRef {
	return OrgRef{id: id}
}

func (r OrgRef) dimensions() map[string]string {
	return nil
}

// Read requests ScopeOrgRead: View organization settings and members.
func (r OrgRef) Read() Check {
	return newRefCheck(ScopeOrgRead, r.id.String(), r.dimensions())
}

// Admin requests ScopeOrgAdmin: Manage organization settings, members, roles and access. Includes removing members and changing what every role can do.
func (r OrgRef) Admin() Check {
	return newRefCheck(ScopeOrgAdmin, r.id.String(), r.dimensions())
}

// DemoAdminRead requests ScopeOrgDemoAdminRead: View what an organization admin can view, such as costs and risk findings, without changing anything. Only the read-only demo organization holds it.
func (r OrgRef) DemoAdminRead() Check {
	return newRefCheck(ScopeOrgDemoAdminRead, r.id.String(), r.dimensions())
}

// HooksIngest requests ScopeOrgHooksIngest: Send session data and telemetry from coding agents to a project.
func (r OrgRef) HooksIngest(project ProjectID) Check {
	dimensions := r.dimensions()
	if dimensions == nil {
		dimensions = map[string]string{}
	}
	dimensions["project_id"] = project.String()
	return newRefCheck(ScopeOrgHooksIngest, r.id.String(), dimensions)
}

// ChatRef names one chat resource for a request.
type ChatRef struct {
	id ChatID
}

// Chat names the chat resource id.
func Chat(id ChatID) ChatRef {
	return ChatRef{id: id}
}

func (r ChatRef) dimensions() map[string]string {
	return nil
}

// Read requests ScopeChatRead: Read and pin other members' agent session transcripts, and reveal secrets flagged in Risk Events. Everyone keeps their own sessions and those of agents they own or edit.
func (r ChatRef) Read() Check {
	return newRefCheck(ScopeChatRead, r.id.String(), r.dimensions())
}

// Write requests ScopeChatWrite: Rename, delete, and give feedback on other members' agent sessions, and read their transcripts. Everyone keeps their own sessions and those of agents they own or edit.
func (r ChatRef) Write() Check {
	return newRefCheck(ScopeChatWrite, r.id.String(), r.dimensions())
}

// ProjectRef names one project resource for a request.
type ProjectRef struct {
	id ProjectID
}

// Project names the project resource id.
func Project(id ProjectID) ProjectRef {
	return ProjectRef{id: id}
}

func (r ProjectRef) dimensions() map[string]string {
	return nil
}

// ChannelsConnect requests ScopeChannelsConnect: Connect to Channels and exchange messages as an authorized instance.
func (r ProjectRef) ChannelsConnect() Check {
	return newRefCheck(ScopeChannelsConnect, r.id.String(), r.dimensions())
}

// ChannelsAdmin requests ScopeChannelsAdmin: Manage Channels settings and member access without reading other members' messages.
func (r ProjectRef) ChannelsAdmin() Check {
	return newRefCheck(ScopeChannelsAdmin, r.id.String(), r.dimensions())
}

// ChannelsReadAll requests ScopeChannelsReadAll: Read other members' private Channels conversations in the project.
func (r ProjectRef) ChannelsReadAll() Check {
	return newRefCheck(ScopeChannelsReadAll, r.id.String(), r.dimensions())
}

// Read requests ScopeProjectRead: View projects and project-related resources.
func (r ProjectRef) Read() Check {
	return newRefCheck(ScopeProjectRead, r.id.String(), r.dimensions())
}

// Write requests ScopeProjectWrite: Create and modify projects and project-related resources.
func (r ProjectRef) Write() Check {
	return newRefCheck(ScopeProjectWrite, r.id.String(), r.dimensions())
}

// PluginWrite requests ScopePluginWrite: Manage plugin contents and publish plugins within the project, without editing referenced skills or MCP servers.
func (r ProjectRef) PluginWrite() Check {
	return newRefCheck(ScopePluginWrite, r.id.String(), r.dimensions())
}

// LogRead requests ScopeLogRead: View every member's tool-call logs and traces in the project, including tool arguments, results, and prompt text. Also shows everyone's MCP connection activity in the project. Everyone keeps the logs of their own sessions and of agents they own. Not implied by project or organization admin access.
func (r ProjectRef) LogRead() Check {
	return newRefCheck(ScopeLogRead, r.id.String(), r.dimensions())
}

// MemoryRead requests ScopeMemoryRead: Search and recall the project's team memory: masked session summaries, memos and digests from every member. The built-in Admin role holds it by default; other roles need an explicit grant.
func (r ProjectRef) MemoryRead() Check {
	return newRefCheck(ScopeMemoryRead, r.id.String(), r.dimensions())
}

// MemoryWrite requests ScopeMemoryWrite: Save memos to the project's team memory, attributed to you.
func (r ProjectRef) MemoryWrite() Check {
	return newRefCheck(ScopeMemoryWrite, r.id.String(), r.dimensions())
}

// MCPServerRef names one mcp resource for a request.
type MCPServerRef struct {
	id      MCPServerID
	project ProjectID
}

// MCPServer names the mcp resource id, in project project.
func MCPServer(id MCPServerID, project ProjectID) MCPServerRef {
	return MCPServerRef{id: id, project: project}
}

func (r MCPServerRef) dimensions() map[string]string {
	return map[string]string{
		"project_id": r.project.String(),
	}
}

// Read requests ScopeMCPRead: View MCP servers and their configuration.
func (r MCPServerRef) Read() Check {
	return newRefCheck(ScopeMCPRead, r.id.String(), r.dimensions())
}

// Write requests ScopeMCPWrite: Change and delete MCP servers and their configuration. Set on the whole project, it also allows adding servers. A person holding it also sees everyone's MCP connection attempts on those servers, and all of the project's connection activity, suspected problems included, when it is set on the whole project with no server left out.
func (r MCPServerRef) Write() Check {
	return newRefCheck(ScopeMCPWrite, r.id.String(), r.dimensions())
}

// Create requests ScopeMCPCreate: Add new MCP servers to a project. The creator can manage each server they add.
func (r MCPServerRef) Create() Check {
	return newRefCheck(ScopeMCPCreate, r.id.String(), r.dimensions())
}

// Connect requests ScopeMCPConnect: Connect to MCP servers and call their tools.
func (r MCPServerRef) Connect() Check {
	return newRefCheck(ScopeMCPConnect, r.id.String(), r.dimensions()).asConnection()
}

// ToolCall requests ScopeMCPConnect with tool and disposition. An empty value is left out of the
// check: a tool with no true hint is unannotated, and an empty disposition
// means the tool's annotations are unknown.
func (r MCPServerRef) ToolCall(tool, disposition string) Check {
	dimensions := r.dimensions()
	if dimensions == nil {
		dimensions = map[string]string{}
	}
	if tool != "" {
		dimensions["tool"] = tool
	}
	if disposition != "" {
		dimensions["disposition"] = disposition
	}
	return newRefCheck(ScopeMCPConnect, r.id.String(), dimensions).asToolCall()
}

// EnvironmentRef names one environment resource for a request.
type EnvironmentRef struct {
	id      EnvironmentID
	project ProjectID
}

// Environment names the environment resource id, in project project.
func Environment(id EnvironmentID, project ProjectID) EnvironmentRef {
	return EnvironmentRef{id: id, project: project}
}

func (r EnvironmentRef) dimensions() map[string]string {
	return map[string]string{
		"project_id": r.project.String(),
	}
}

// Read requests ScopeEnvironmentRead: View environments and their entries within the project, including secret values.
func (r EnvironmentRef) Read() Check {
	return newRefCheck(ScopeEnvironmentRead, r.id.String(), r.dimensions())
}

// Write requests ScopeEnvironmentWrite: Add, edit, clone, and remove environments within the project.
func (r EnvironmentRef) Write() Check {
	return newRefCheck(ScopeEnvironmentWrite, r.id.String(), r.dimensions())
}

// SkillRef names one skill resource for a request.
type SkillRef struct {
	id SkillID
}

// Skill names the skill resource id.
func Skill(id SkillID) SkillRef {
	return SkillRef{id: id}
}

func (r SkillRef) dimensions() map[string]string {
	return nil
}

// Read requests ScopeSkillRead: View skills within the project.
func (r SkillRef) Read() Check {
	return newRefCheck(ScopeSkillRead, r.id.String(), r.dimensions())
}

// Write requests ScopeSkillWrite: Create and modify skills within the project.
func (r SkillRef) Write() Check {
	return newRefCheck(ScopeSkillWrite, r.id.String(), r.dimensions())
}

// AssistantRef names one assistant resource for a request.
type AssistantRef struct {
	id      AssistantID
	project ProjectID
}

// Assistant names the assistant resource id, in project project.
func Assistant(id AssistantID, project ProjectID) AssistantRef {
	return AssistantRef{id: id, project: project}
}

func (r AssistantRef) dimensions() map[string]string {
	return map[string]string{
		"project_id": r.project.String(),
	}
}

// Read requests ScopeAssistantRead: View and interact with assistants within the project.
func (r AssistantRef) Read() Check {
	return newRefCheck(ScopeAssistantRead, r.id.String(), r.dimensions())
}

// Write requests ScopeAssistantWrite: Create and modify assistants within the project.
func (r AssistantRef) Write() Check {
	return newRefCheck(ScopeAssistantWrite, r.id.String(), r.dimensions())
}

// AgentRef names one agent resource for a request.
type AgentRef struct {
	id AgentID
}

// Agent names the agent resource id.
func Agent(id AgentID) AgentRef {
	return AgentRef{id: id}
}

func (r AgentRef) dimensions() map[string]string {
	return nil
}

// Read requests ScopeAgentRead: View agents and their settings.
func (r AgentRef) Read() Check {
	return newRefCheck(ScopeAgentRead, r.id.String(), r.dimensions())
}

// Write requests ScopeAgentWrite: Create, configure, and manage agents.
func (r AgentRef) Write() Check {
	return newRefCheck(ScopeAgentWrite, r.id.String(), r.dimensions())
}

// Authorize requests ScopeAgentAuthorize: Authorize agents and manage their credentials.
func (r AgentRef) Authorize() Check {
	return newRefCheck(ScopeAgentAuthorize, r.id.String(), r.dimensions())
}

// Transfer requests ScopeAgentTransfer: Hand an agent to another owner. The previous owner loses control of it.
func (r AgentRef) Transfer() Check {
	return newRefCheck(ScopeAgentTransfer, r.id.String(), r.dimensions())
}

// DeviceAgentRef names one device_agent resource for a request.
type DeviceAgentRef struct {
	id DeviceAgentID
}

// DeviceAgent names the device_agent resource id.
func DeviceAgent(id DeviceAgentID) DeviceAgentRef {
	return DeviceAgentRef{id: id}
}

func (r DeviceAgentRef) dimensions() map[string]string {
	return nil
}

// Authorize requests ScopeDeviceAgentAuthorize: Issue a member's device agent key from the organization's install key, given only the member's email.
func (r DeviceAgentRef) Authorize() Check {
	return newRefCheck(ScopeDeviceAgentAuthorize, r.id.String(), r.dimensions())
}

// Sync requests ScopeDeviceAgentSync: Let a device agent sync its plugins and report back for the member or agent it runs as.
func (r DeviceAgentRef) Sync() Check {
	return newRefCheck(ScopeDeviceAgentSync, r.id.String(), r.dimensions())
}

// WorkloadRef names one workload resource for a request.
type WorkloadRef struct {
	id WorkloadID
}

// Workload names the workload resource id.
func Workload(id WorkloadID) WorkloadRef {
	return WorkloadRef{id: id}
}

func (r WorkloadRef) dimensions() map[string]string {
	return nil
}

// Read requests ScopeWorkloadRead: View workload identity trust policy: issuers, admitted subjects, and assigned agents.
func (r WorkloadRef) Read() Check {
	return newRefCheck(ScopeWorkloadRead, r.id.String(), r.dimensions())
}

// Write requests ScopeWorkloadWrite: Register workload issuers, admit and withdraw subjects, and assign agents to workloads.
func (r WorkloadRef) Write() Check {
	return newRefCheck(ScopeWorkloadWrite, r.id.String(), r.dimensions())
}

// Collections name every resource of one kind inside a project or an
// organization, for requests with no single resource: listing, creating, or a
// lookup that found nothing. Each is the kind's permission with the parent's
// id as the resource.

// ChatCollection names every chat resource of one project.
type ChatCollection struct{ project ProjectID }

// Chats names every chat resource of project.
func Chats(project ProjectID) ChatCollection {
	return ChatCollection{project: project}
}

// Read requests ScopeChatRead on every chat resource of the project.
func (c ChatCollection) Read() Check {
	return Chat(ChatID{id: c.project.id}).Read()
}

// Write requests ScopeChatWrite on every chat resource of the project.
func (c ChatCollection) Write() Check {
	return Chat(ChatID{id: c.project.id}).Write()
}

// MCPServerCollection names every mcp resource of one project.
type MCPServerCollection struct{ project ProjectID }

// MCPServers names every mcp resource of project.
func MCPServers(project ProjectID) MCPServerCollection {
	return MCPServerCollection{project: project}
}

// Read requests ScopeMCPRead on every mcp resource of the project.
func (c MCPServerCollection) Read() Check {
	return MCPServer(MCPServerID{id: c.project.id}, c.project).Read()
}

// Write requests ScopeMCPWrite on every mcp resource of the project.
func (c MCPServerCollection) Write() Check {
	return MCPServer(MCPServerID{id: c.project.id}, c.project).Write()
}

// Create requests ScopeMCPCreate on every mcp resource of the project.
func (c MCPServerCollection) Create() Check {
	return MCPServer(MCPServerID{id: c.project.id}, c.project).Create()
}

// Connect requests ScopeMCPConnect on every mcp resource of the project.
func (c MCPServerCollection) Connect() Check {
	return MCPServer(MCPServerID{id: c.project.id}, c.project).Connect()
}

// EnvironmentCollection names every environment resource of one project.
type EnvironmentCollection struct{ project ProjectID }

// Environments names every environment resource of project.
func Environments(project ProjectID) EnvironmentCollection {
	return EnvironmentCollection{project: project}
}

// Read requests ScopeEnvironmentRead on every environment resource of the project.
func (c EnvironmentCollection) Read() Check {
	return Environment(EnvironmentID{id: c.project.id}, c.project).Read()
}

// Write requests ScopeEnvironmentWrite on every environment resource of the project.
func (c EnvironmentCollection) Write() Check {
	return Environment(EnvironmentID{id: c.project.id}, c.project).Write()
}

// SkillCollection names every skill resource of one project.
type SkillCollection struct{ project ProjectID }

// Skills names every skill resource of project.
func Skills(project ProjectID) SkillCollection {
	return SkillCollection{project: project}
}

// Read requests ScopeSkillRead on every skill resource of the project.
func (c SkillCollection) Read() Check {
	return Skill(SkillID{id: c.project.id}).Read()
}

// Write requests ScopeSkillWrite on every skill resource of the project.
func (c SkillCollection) Write() Check {
	return Skill(SkillID{id: c.project.id}).Write()
}

// AssistantCollection names every assistant resource of one project.
type AssistantCollection struct{ project ProjectID }

// Assistants names every assistant resource of project.
func Assistants(project ProjectID) AssistantCollection {
	return AssistantCollection{project: project}
}

// Read requests ScopeAssistantRead on every assistant resource of the project.
func (c AssistantCollection) Read() Check {
	return Assistant(AssistantID{id: c.project.id}, c.project).Read()
}

// Write requests ScopeAssistantWrite on every assistant resource of the project.
func (c AssistantCollection) Write() Check {
	return Assistant(AssistantID{id: c.project.id}, c.project).Write()
}

// AgentCollection names every agent resource of one organization.
type AgentCollection struct{ org OrgID }

// Agents names every agent resource of org.
func Agents(org OrgID) AgentCollection {
	return AgentCollection{org: org}
}

// Read requests ScopeAgentRead on every agent resource of the organization.
func (c AgentCollection) Read() Check {
	return Agent(AgentID{id: c.org.id}).Read()
}

// Write requests ScopeAgentWrite on every agent resource of the organization.
func (c AgentCollection) Write() Check {
	return Agent(AgentID{id: c.org.id}).Write()
}

// Authorize requests ScopeAgentAuthorize on every agent resource of the organization.
func (c AgentCollection) Authorize() Check {
	return Agent(AgentID{id: c.org.id}).Authorize()
}

// Transfer requests ScopeAgentTransfer on every agent resource of the organization.
func (c AgentCollection) Transfer() Check {
	return Agent(AgentID{id: c.org.id}).Transfer()
}

// DeviceAgentCollection names every device_agent resource of one organization.
type DeviceAgentCollection struct{ org OrgID }

// DeviceAgents names every device_agent resource of org.
func DeviceAgents(org OrgID) DeviceAgentCollection {
	return DeviceAgentCollection{org: org}
}

// Authorize requests ScopeDeviceAgentAuthorize on every device_agent resource of the organization.
func (c DeviceAgentCollection) Authorize() Check {
	return DeviceAgent(DeviceAgentID{id: c.org.id}).Authorize()
}

// Sync requests ScopeDeviceAgentSync on every device_agent resource of the organization.
func (c DeviceAgentCollection) Sync() Check {
	return DeviceAgent(DeviceAgentID{id: c.org.id}).Sync()
}

// WorkloadCollection names every workload resource of one organization.
type WorkloadCollection struct{ org OrgID }

// Workloads names every workload resource of org.
func Workloads(org OrgID) WorkloadCollection {
	return WorkloadCollection{org: org}
}

// Read requests ScopeWorkloadRead on every workload resource of the organization.
func (c WorkloadCollection) Read() Check {
	return Workload(WorkloadID{id: c.org.id}).Read()
}

// Write requests ScopeWorkloadWrite on every workload resource of the organization.
func (c WorkloadCollection) Write() Check {
	return Workload(WorkloadID{id: c.org.id}).Write()
}

// Kinds without a generated ref, and the hand-written constructor each uses:
//
//   - inference: InferenceExecuteCheck: the project is both the resource and its parent
//   - mcp_auth_client: MCPAuthClientCheck: client type, connection owner and upstream client come from the client row
//   - risk_policy: RiskPolicyApplies: evaluation pairs the policy with its bypass exemption
