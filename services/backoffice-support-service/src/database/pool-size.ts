const DEFAULT_MAX_CONNECTIONS = 3;

export function maxConnections(): number {
  const value = process.env.DB_MAX_CONNS;
  if (!value) return DEFAULT_MAX_CONNECTIONS;
  const connections = Number(value);
  if (!Number.isInteger(connections) || connections < 2 || connections > 200) {
    throw new Error('DB_MAX_CONNS must be a number between 2 and 200');
  }
  return connections;
}
