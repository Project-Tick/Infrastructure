<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { GlButton, GlBadge, GlCard, GlIcon } from '@gitlab/ui';
import CLAView from './CLAView.vue';

interface Session {
  username: string;
  display_name: string;
}
interface Overview {
  projects: number;
  runners: number;
  active_executions: number;
  total_executions: number;
  polling_enabled: boolean;
}
interface Execution {
  id: string;
  gitlab_job_id: number;
  gitlab_project_id: number;
  job_name: string;
  runner_label: string;
  executor: string;
  state: string;
  failure_reason: string;
  created_at: string;
}
interface Runner {
  system_id: string;
  gitlab_runner_id: number;
  executor: string;
  tag: string;
  verified_at: string;
}
const session = ref<Session | null>(null);
const admin = ref(false);
const loading = ref(true);
const error = ref('');
const dashboardError = ref('');
const oauthConfigured = ref(false);
const localPreview = ref(false);
const overview = ref<Overview | null>(null);
const executions = ref<Execution[]>([]);
const runners = ref<Runner[]>([]);
const view = ref<'overview' | 'executions' | 'runners' | 'cla'>('overview');
const dark = ref(window.matchMedia('(prefers-color-scheme: dark)').matches);
const title = computed(() => ({ overview: 'Overview', executions: 'Executions', runners: 'Runners', cla: 'CLA' })[view.value]);

function applyTheme() {
  document.documentElement.classList.toggle('gl-dark', dark.value);
}
function toggleTheme() {
  dark.value = !dark.value;
  applyTheme();
}
function formatDate(value: string) {
  return new Date(value).toLocaleString();
}
function badgeVariant(state: string) {
  if (state === 'succeeded') return 'success';
  if (state === 'failed') return 'danger';
  if (state === 'canceled') return 'warning';
  if (state === 'running') return 'info';
  return 'neutral';
}
async function json<T>(path: string): Promise<T> {
  const response = await fetch(path);
  if (!response.ok) throw new Error('Request failed');
  return response.json();
}
async function refresh() {
  dashboardError.value = '';
  try {
    [overview.value, executions.value, runners.value] = await Promise.all([
      json<Overview>('/api/v1/overview'),
      json<Execution[]>('/api/v1/executions'),
      json<Runner[]>('/api/v1/runners'),
    ]);
  } catch {
    dashboardError.value = 'Unable to load execution data.';
  }
}
onMounted(async () => {
  applyTheme();
  try {
    const data = await json<{ user: Session | null; admin: boolean; oauth_configured: boolean; local_preview: boolean }>('/api/v1/session');
    session.value = data.user;
    admin.value = data.admin;
    oauthConfigured.value = data.oauth_configured;
    localPreview.value = data.local_preview;
    if (admin.value) await refresh();
  } catch {
    error.value = 'Unable to connect to Foreman.';
  } finally {
    loading.value = false;
  }
});
</script>

<template>
  <div class="shell">
    <header class="topbar">
      <a class="brand" href="/"><GlIcon name="pipeline" /> Foreman <span>3.0</span></a>
      <div class="header-actions">
        <GlButton :icon="dark ? 'sun' : 'moon'" category="tertiary" :aria-label="dark ? 'Light theme' : 'Dark theme'" @click="toggleTheme" />
        <span v-if="session" class="username">{{ session.username }}</span>
        <form v-if="session" method="post" action="/auth/logout"><GlButton category="secondary" type="submit">Sign out</GlButton></form>
      </div>
    </header>
    <div class="layout" :class="{ 'with-nav': session }">
      <nav v-if="session" aria-label="Main navigation">
        <button :aria-current="view === 'overview' ? 'page' : undefined" @click="view = 'overview'"><GlIcon name="overview" /> Overview</button>
        <button v-if="admin" :aria-current="view === 'executions' ? 'page' : undefined" @click="view = 'executions'"><GlIcon name="pipeline" /> Executions</button>
        <button v-if="admin" :aria-current="view === 'runners' ? 'page' : undefined" @click="view = 'runners'"><GlIcon name="rocket" /> Runners</button>
      <button :aria-current="view === 'cla' ? 'page' : undefined" @click="view = 'cla'"><GlIcon name="document" /> CLA</button>
      </nav>
      <main>
        <div class="title">
          <div><p class="crumb">Foreman / {{ title }}</p><h1>{{ title }}</h1></div>
          <GlButton v-if="admin && view !== 'cla'" icon="retry" @click="refresh">Refresh</GlButton>
        </div>
        <p v-if="loading" role="status">Loading…</p>
        <p v-else-if="error" role="alert">{{ error }}</p>
        <GlCard v-else-if="!session">
          <template #header><h2>Sign in to Foreman</h2></template>
          <p>Connect your GitLab account to access your workspace.</p>
          <GlButton v-if="oauthConfigured" category="primary" variant="confirm" href="/auth/gitlab">Sign in with GitLab</GlButton>
          <form v-else-if="localPreview" method="post" action="/auth/local-preview"><GlButton variant="confirm" category="primary" type="submit">Open local preview</GlButton></form>
          <p v-else role="status">GitLab OAuth has not been configured.</p>
        </GlCard>
        <CLAView v-else-if="view === 'cla'" />
        <GlCard v-else-if="!admin">
          <template #header><h2>Welcome, {{ session.display_name || session.username }}</h2></template>
          <p>Your GitLab account is connected.</p>
        </GlCard>
        <template v-else>
          <p v-if="dashboardError" role="alert">{{ dashboardError }}</p>
          <template v-if="overview">
            <div v-if="view === 'overview'" class="stats">
              <GlCard><span class="stat-label">Projects</span><strong>{{ overview.projects }}</strong></GlCard>
              <GlCard><span class="stat-label">Verified runners</span><strong>{{ overview.runners }}</strong></GlCard>
              <GlCard><span class="stat-label">Active jobs</span><strong>{{ overview.active_executions }}</strong></GlCard>
              <GlCard><span class="stat-label">Total executions</span><strong>{{ overview.total_executions }}</strong></GlCard>
            </div>
            <GlCard v-if="view === 'overview' || view === 'executions'">
              <template #header><div class="card-title"><h2>Recent executions</h2><GlBadge :variant="overview.polling_enabled ? 'success' : 'neutral'">{{ overview.polling_enabled ? 'Polling enabled' : 'Polling paused' }}</GlBadge></div></template>
              <div v-if="!executions.length" class="empty"><GlIcon name="pipeline" :size="32" /><p>No executions yet.</p></div>
              <div v-else class="table-scroll">
                <table>
                  <thead><tr><th>Job</th><th>Project ID</th><th>Runner</th><th>Status</th><th>Created</th></tr></thead>
                  <tbody>
                    <tr v-for="item in executions" :key="item.id">
                      <td><strong>{{ item.job_name }}</strong><div class="subtle">#{{ item.gitlab_job_id }}</div></td>
                      <td>{{ item.gitlab_project_id }}</td>
                      <td>{{ item.runner_label }}<div class="subtle">{{ item.executor }}</div></td>
                      <td><GlBadge :variant="badgeVariant(item.state)">{{ item.state }}</GlBadge><div v-if="item.failure_reason" class="subtle">{{ item.failure_reason }}</div></td>
                      <td>{{ formatDate(item.created_at) }}</td>
                    </tr>
                  </tbody>
                </table>
              </div>
            </GlCard>
            <GlCard v-else>
              <template #header><h2>Runner managers</h2></template>
              <div v-if="!runners.length" class="empty"><GlIcon name="rocket" :size="32" /><p>No verified runner managers.</p></div>
              <div v-else class="table-scroll">
                <table><thead><tr><th>System ID</th><th>GitLab runner ID</th><th>Executor</th><th>Tag</th><th>Last verified</th></tr></thead>
                  <tbody><tr v-for="runner in runners" :key="runner.system_id"><td>{{ runner.system_id }}</td><td>{{ runner.gitlab_runner_id }}</td><td>{{ runner.executor }}</td><td>{{ runner.tag }}</td><td>{{ formatDate(runner.verified_at) }}</td></tr></tbody>
                </table>
              </div>
            </GlCard>
          </template>
        </template>
      </main>
    </div>
  </div>
</template>
