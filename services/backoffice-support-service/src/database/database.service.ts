import { Injectable, OnModuleDestroy, OnModuleInit } from '@nestjs/common';
import { Pool, PoolClient, QueryResult } from 'pg';
import { queryLimits } from './query-limits';
import { maxConnections } from './pool-size';

@Injectable()
export class DatabaseService implements OnModuleInit, OnModuleDestroy {
  private pool: Pool | null = null;
  private connected = false;
  private pinging = false;

  onModuleInit() {
    const connectionString =
      process.env.DATABASE_URL_SUPPORT ||
      'postgres://support_svc_user:support_secret@localhost:5432/commerce_lab?sslmode=disable&search_path=support';

    this.pool = new Pool({
      connectionString,
      max: maxConnections(),
      idleTimeoutMillis: 30000,
      connectionTimeoutMillis: 5000,
      ...queryLimits(),
    });

    this.pool.on('error', (err) => {
      console.error('[database-service] Unexpected pg client error:', err.message);
    });
    this.refreshConnectionState();
  }

  lastKnownConnected(): boolean {
    return this.connected;
  }

  refreshConnectionState(): void {
    if (this.pinging) return;
    this.pinging = true;
    void this.ping().finally(() => {
      this.pinging = false;
    });
  }

  async onModuleDestroy() {
    if (this.pool) {
      await this.pool.end();
      this.pool = null;
    }
  }

  async query<T extends Record<string, any> = any>(
    text: string,
    params?: any[],
  ): Promise<QueryResult<T>> {
    if (!this.pool) {
      throw new Error('Database pool is not initialized');
    }
    return this.pool.query<T>(text, params);
  }

  async ping(): Promise<boolean> {
    if (!this.pool) return false;
    try {
      const res = await this.pool.query('SELECT 1 as ok');
      this.connected = res.rows[0]?.ok === 1;
    } catch {
      this.connected = false;
    }
    return this.connected;
  }

  async transaction<T>(work: (client: PoolClient) => Promise<T>): Promise<T> {
    if (!this.pool) {
      throw new Error('Database pool is not initialized');
    }
    const client = await this.pool.connect();
    let releaseError: Error | undefined;
    try {
      await client.query('BEGIN');
      const result = await work(client);
      await client.query('COMMIT');
      return result;
    } catch (error) {
      try {
        await client.query('ROLLBACK');
      } catch (rollbackError) {
        releaseError = new AggregateError([error, rollbackError], 'Database transaction and rollback failed');
        throw releaseError;
      }
      throw error;
    } finally {
      client.release(releaseError);
    }
  }

  getPool(): Pool | null {
    return this.pool;
  }
}
