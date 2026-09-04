import { parseJsonPreservingNumbers } from '../wire/canonical-json';
import { JsonNumber, WireError, type JsonObject, type JsonValue } from '../wire/types';

export interface OperationEnvelopeEdge { id: string; source: string; target: string; type: string; gate_mode?: string; metadata?: JsonValue }
export interface OperationEnvelopeImport { batch_id: string; source: string; source_id?: string }
export interface OperationEnvelope {
  schema: string; domain: string; op: string; repository: string; targets?: string[]; task_id?: string;
  policy: string; policy_event_id: string; parents?: string[]; base_checkpoint?: string; grant?: string;
  workflow?: string; workflow_event_id?: string; field?: string; element_id?: string; observed_adds?: string[];
  edge_id?: string; edge?: OperationEnvelopeEdge; value?: JsonValue; import?: OperationEnvelopeImport;
}

function fail(message: string): never { throw new WireError('operation', message); }
function object(value: JsonValue | undefined, field: string): JsonObject {
  if (value === undefined || value === null || typeof value !== 'object' || Array.isArray(value) || value instanceof JsonNumber) fail(`${field} must be an object`);
  return value as JsonObject;
}
function stringValue(value: JsonValue | undefined, field: string): string {
  if (value === undefined || value === null) return '';
  if (typeof value !== 'string') fail(`${field} must be a string`);
  return value;
}
function stringArray(value: JsonValue | undefined, field: string): string[] {
  if (value === undefined || value === null) return [];
  if (!Array.isArray(value)) fail(`${field} must be an array`);
  return value.map((entry, index) => stringValue(entry, `${field}[${index}]`));
}
function rejectUnknown(source: JsonObject, fields: readonly string[], field: string): void {
  for (const key of Object.keys(source)) if (!fields.includes(key)) fail(`${field}: unknown field ${JSON.stringify(key)}`);
}
function edge(value: JsonValue | undefined): OperationEnvelopeEdge | undefined {
  if (value === undefined || value === null) return undefined;
  const source = object(value, 'edge'); rejectUnknown(source, ['id', 'source', 'target', 'type', 'gate_mode', 'metadata'], 'edge');
  const gateMode = stringValue(source['gate_mode'], 'edge.gate_mode');
  return { id: stringValue(source['id'], 'edge.id'), source: stringValue(source['source'], 'edge.source'), target: stringValue(source['target'], 'edge.target'), type: stringValue(source['type'], 'edge.type'), ...(gateMode ? { gate_mode: gateMode } : {}), ...(Object.prototype.hasOwnProperty.call(source, 'metadata') ? { metadata: source['metadata'] as JsonValue } : {}) };
}
function importMetadata(value: JsonValue | undefined): OperationEnvelopeImport | undefined {
  if (value === undefined || value === null) return undefined;
  const source = object(value, 'import'); rejectUnknown(source, ['batch_id', 'source', 'source_id'], 'import');
  const sourceId = stringValue(source['source_id'], 'import.source_id');
  return { batch_id: stringValue(source['batch_id'], 'import.batch_id'), source: stringValue(source['source'], 'import.source'), ...(sourceId ? { source_id: sourceId } : {}) };
}
const fields = ['schema', 'domain', 'op', 'repository', 'targets', 'task_id', 'policy', 'policy_event_id', 'parents', 'base_checkpoint', 'grant', 'workflow', 'workflow_event_id', 'field', 'element_id', 'observed_adds', 'edge_id', 'edge', 'value', 'import'] as const;

/** Strictly decodes the shared operation envelope without assigning domain semantics. */
export function decodeOperationEnvelope(content: string): OperationEnvelope {
  let decoded: JsonValue;
  try { decoded = parseJsonPreservingNumbers(content, true); } catch (error) { fail(`decode operation content: ${(error as Error).message}`); }
  const source = object(decoded, 'content'); rejectUnknown(source, fields, 'content');
  const targets = stringArray(source['targets'], 'targets'); const parents = stringArray(source['parents'], 'parents'); const observedAdds = stringArray(source['observed_adds'], 'observed_adds');
  const optional = (key: string) => stringValue(source[key], key);
  const decodedEdge = edge(source['edge']); const decodedImport = importMetadata(source['import']);
  return {
    schema: optional('schema'), domain: optional('domain'), op: optional('op'), repository: optional('repository'),
    ...(targets.length ? { targets } : {}), ...(optional('task_id') ? { task_id: optional('task_id') } : {}),
    policy: optional('policy'), policy_event_id: optional('policy_event_id'), ...(parents.length ? { parents } : {}),
    ...(optional('base_checkpoint') ? { base_checkpoint: optional('base_checkpoint') } : {}), ...(optional('grant') ? { grant: optional('grant') } : {}),
    ...(optional('workflow') ? { workflow: optional('workflow') } : {}), ...(optional('workflow_event_id') ? { workflow_event_id: optional('workflow_event_id') } : {}),
    ...(optional('field') ? { field: optional('field') } : {}), ...(optional('element_id') ? { element_id: optional('element_id') } : {}),
    ...(observedAdds.length ? { observed_adds: observedAdds } : {}), ...(optional('edge_id') ? { edge_id: optional('edge_id') } : {}),
    ...(decodedEdge ? { edge: decodedEdge } : {}), ...(Object.prototype.hasOwnProperty.call(source, 'value') ? { value: source['value'] as JsonValue } : {}), ...(decodedImport ? { import: decodedImport } : {}),
  };
}
