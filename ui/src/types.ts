export interface Identity { user: string; csrf: string; expires: string }
export interface Mount { path: string; device: string; type: string; total: number | null; used: number | null; available: number | null }
export interface Disk { name: string; model: string; size: number; temperature: number | null; smart: string }
export interface Raid { name: string; level: string; state: string; degraded: number | null; progress: number | null; sync: string; members: { name: string; state: string }[] }
export interface Host {
  time: number; hostname: string; os: string; kernel: string; uptime: number | null;
  cpu: number | null; temperature: number | null; cores: { name: string; usage: number | null }[];
  load: number[]; ramTotal: number | null; ramUsed: number | null; swapTotal: number | null; swapUsed: number | null;
  read: number | null; write: number | null; rx: number | null; tx: number | null;
  mounts: Mount[]; disks: Disk[]; arrays: Raid[]; raidAvailable: boolean;
}
export interface Metrics { host: Host | null; available: boolean; containers: { running: number; stopped: number } | null }
export interface Point {
  time: number; cpu: number | null; ram: number | null; temperature: number | null;
  rx: number | null; tx: number | null; read: number | null; write: number | null;
}
export interface Port { ip: string; private: number; public: number; type: string }
export interface Container { id: string; name: string; image: string; state: string; status: string; project: string; manage: boolean; ports: Port[]; created: number }
export interface Detail { id: string; image: string; state: string; health: string; started: string; finished: string; restartCount: number; exitCode: number; manage: boolean; project: string; user: string }
export interface Stats { cpu: number | null; memory: number; limit: number; rx: number; tx: number }
export interface Command { id: string; target: string; timeout: number }
export interface Shortcut { id: number; command: string; name: string; description: string; icon: string; category: string; pinned: boolean; confirm: boolean; position: number }
export interface Run { id: string; shortcut: number; command: string; actor: string; started: number; ended: number | null; status: string; exitCode: number | null; detail: string }
export interface Log { type?: string; stream?: string; text?: string; status?: string; exitCode?: number }
export interface Target { id: string; name: string; user: string }
export interface Settings { auth: string; docker: boolean; dockerWrites: boolean; actions: boolean; terminal: boolean; host: boolean; retention: number }
export interface Audit { time: number; actor: string; action: string; target: string; result: string }
