export interface PermissionRequest {
  sessionId: string;
  toolCall: { toolCallId: string; title: string };
  options: Array<{ optionId: string; kind: string; name: string }>;
}

export interface ClientOptions {
  executable?: string;
  args?: string[];
  cwd?: string;
  env?: Record<string, string>;
  handshakeTimeoutMs?: number;
  queueLimit?: number;
  cancelTimeoutMs?: number;
  onPermission?: (request: PermissionRequest) => boolean | Promise<boolean>;
  onQuestion?: (sessionId: string, question: string, input: { question: string; options?: string[]; multi_select?: boolean; other?: boolean; cancel_message?: string }) => string | Promise<string>;
}

export interface SessionSummary {
  id: string;
  name?: string;
  preview?: string;
  cwd?: string;
  updatedAt?: string;
}

export interface SessionStatus {
  cwd: string;
  model: string;
  provider: string;
  sessionId: string;
  workMode: string;
  autoCommit: boolean;
  messages: number;
  snapshot: Record<string, unknown>;
}

export interface LoadedSession {
  sessionId: string;
  model: string;
  messageCount: number;
  status: string;
}

export interface PromptOptions {
  onText?: (chunk: string) => void;
  signal?: AbortSignal;
  timeoutMs?: number;
}

export interface PromptResult {
  text: string;
  stopReason: string;
}

export interface WireEvent {
  type: string;
  seq: number;
  at: string;
  data?: unknown;
  ignorable?: boolean;
  surface_op?: { op: string; start?: number; end?: number };
  source_event_seqs?: number[];
}

export interface EventFollower extends AsyncIterableIterator<WireEvent> {
  return(): Promise<IteratorResult<WireEvent>>;
}

export class RPCError extends Error {
  readonly code: number;
  constructor(code: number, message: string);
}

export class ReflectClient {
  private constructor();
  static start(options?: ClientOptions): Promise<ReflectClient>;
  newSession(cwd: string): Promise<string>;
  loadSession(sessionId: string): Promise<LoadedSession>;
  listSessions(): Promise<SessionSummary[]>;
  status(sessionId: string): Promise<SessionStatus>;
  events(sessionId: string, options?: { after?: number; limit?: number }): Promise<{ events: WireEvent[]; next: number; more: boolean }>;
  watchEvents(sessionId: string, options?: { after?: number; limit?: number; waitMillis?: number; signal?: AbortSignal }): Promise<{ events: WireEvent[]; next: number; more: boolean }>;
  followEvents(sessionId: string, options?: { after?: number; limit?: number; signal?: AbortSignal }): EventFollower;
  releaseSession(sessionId: string): Promise<{ sessionId: string }>;
  setMode(sessionId: string, mode: "act" | "plan" | "review"): Promise<{ sessionId: string; workMode: string }>;
  setWorkspace(sessionId: string, cwd: string): Promise<{ sessionId: string; cwd: string }>;
  prompt(sessionId: string, text: string, options?: PromptOptions): Promise<PromptResult>;
  enqueue(sessionId: string, text: string, options?: PromptOptions): Promise<PromptResult>;
  cancel(sessionId: string): Promise<void>;
  close(): Promise<void>;
}
