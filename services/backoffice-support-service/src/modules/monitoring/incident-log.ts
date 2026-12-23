import { Incident, IncidentKind } from './monitoring.types';

const MAX_RESOLVED = 100;

interface Entry {
  sequence: number;
  kind: IncidentKind;
  target: string;
  startedAt: number;
  resolvedAt: number | null;
}

const iso = (at: number) => new Date(at).toISOString();

export class IncidentLog {
  private sequence = 0;
  private readonly open = new Map<string, Entry>();
  private resolved: Entry[] = [];

  setActive(kind: IncidentKind, target: string, active: boolean, at: number): void {
    const key = `${kind}:${target}`;
    const current = this.open.get(key);
    if (active && !current) {
      this.open.set(key, this.entry(kind, target, at, null));
    } else if (!active && current) {
      this.open.delete(key);
      this.archive({ ...current, resolvedAt: at });
    }
  }

  recordPoint(kind: IncidentKind, target: string, startedAt: number, resolvedAt: number): void {
    this.archive(this.entry(kind, target, startedAt, resolvedAt));
  }

  list(): Incident[] {
    return [...this.open.values(), ...this.resolved]
      .sort((a, b) => b.startedAt - a.startedAt || b.sequence - a.sequence)
      .map(({ sequence, kind, target, startedAt, resolvedAt }) => ({
        id: `inc-${sequence}`,
        kind,
        target,
        startedAt: iso(startedAt),
        resolvedAt: resolvedAt === null ? null : iso(resolvedAt),
      }));
  }

  private entry(kind: IncidentKind, target: string, startedAt: number, resolvedAt: number | null): Entry {
    this.sequence += 1;
    return { sequence: this.sequence, kind, target, startedAt, resolvedAt };
  }

  private archive(entry: Entry): void {
    this.resolved = [...this.resolved, entry].slice(-MAX_RESOLVED);
  }
}
