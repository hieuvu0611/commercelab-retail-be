export interface SeriesSpec {
  path: string;
  method?: string;
  status?: Record<string, number>;
  buckets?: Record<string, number>;
}

export function exposition(series: SeriesSpec[], extra: string[] = [], startTime?: number): string {
  const lines = ['# TYPE commercelab_http_requests_total counter', ...extra];
  if (startTime !== undefined) {
    lines.push(`commercelab_process_start_time_seconds{service="svc"} ${startTime}`);
  }
  for (const { path, method = 'GET', status = {}, buckets = {} } of series) {
    const labels = `method="${method}",path="${path}",service="svc"`;
    for (const [code, count] of Object.entries(status)) {
      lines.push(`commercelab_http_requests_total{${labels},status="${code}"} ${count}`);
    }
    for (const [le, count] of Object.entries(buckets)) {
      lines.push(`commercelab_http_request_duration_seconds_bucket{${labels},le="${le}"} ${count}`);
    }
  }
  return `${lines.join('\n')}\n`;
}
