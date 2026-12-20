<script setup lang="ts">
import { computed, onMounted, ref } from 'vue';
import { GlBadge, GlButton, GlCard } from '@gitlab/ui';

interface Agreement {
  id: number;
  kind: 'icla' | 'ccla';
  version: string;
  text_body: string;
  text_sha256: string;
}
interface Signature {
  id: number;
  agreement_id: number;
  organization: string;
  signed_at: string;
}
const agreements = ref<Agreement[]>([]);
const signatures = ref<Signature[]>([]);
const selectedID = ref<number | null>(null);
const selected = computed(() => agreements.value.find((item) => item.id === selectedID.value));
const signed = computed(() => signatures.value.filter((item) => item.agreement_id === selectedID.value));
const consent = ref(false);
const organization = ref('');
const authority = ref(false);
const loading = ref(true);
const saving = ref(false);
const error = ref('');

async function load() {
  const [docs, signedDocs] = await Promise.all([fetch('/api/v1/cla/agreements'), fetch('/api/v1/cla/signatures')]);
  if (!docs.ok || !signedDocs.ok) throw new Error('Loading failed');
  agreements.value = await docs.json();
  signatures.value = await signedDocs.json();
  if (!selected.value) selectedID.value = agreements.value[0]?.id ?? null;
}
function select(id: number) {
  selectedID.value = id;
  consent.value = false;
  authority.value = false;
  organization.value = '';
  error.value = '';
}
async function sign() {
  const doc = selected.value;
  if (!doc || !consent.value || saving.value) return;
  saving.value = true;
  error.value = '';
  try {
    const response = await fetch('/api/v1/cla/signatures', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        agreement_id: doc.id,
        sha256: doc.text_sha256,
        consent: consent.value,
        organization: doc.kind === 'ccla' ? organization.value : '',
        authority_confirmed: doc.kind === 'ccla' && authority.value,
      }),
    });
    if (response.status === 409) {
      await load();
      consent.value = false;
      authority.value = false;
      error.value = 'The agreement changed. Review the current version before signing.';
      return;
    }
    if (!response.ok) throw new Error('Signing failed');
    consent.value = false;
    authority.value = false;
    await load();
  } catch {
    error.value = 'Unable to save your signature. Please try again.';
  } finally {
    saving.value = false;
  }
}
onMounted(async () => {
  try { await load(); }
  catch { error.value = 'Unable to load agreements.'; }
  finally { loading.value = false; }
});
</script>

<template>
  <p v-if="loading" role="status">Loading agreements…</p>
  <p v-else-if="error" role="alert">{{ error }}</p>
  <GlCard v-if="!loading && !agreements.length">
    <p>No active contributor agreements are available.</p>
  </GlCard>
  <template v-if="selected">
    <div class="agreement-tabs">
      <GlButton v-for="doc in agreements" :key="doc.id" :variant="doc.id === selectedID ? 'confirm' : 'default'" @click="select(doc.id)">
        {{ doc.kind === 'icla' ? 'Individual CLA' : 'Corporate CLA' }}
      </GlButton>
    </div>
    <GlCard>
      <template #header><div class="card-title"><h2>{{ selected.kind.toUpperCase() }} · {{ selected.version }}</h2><GlBadge v-if="signed.length" variant="success">Signed</GlBadge></div></template>
      <pre class="agreement-text" tabindex="0">{{ selected.text_body }}</pre>
      <p v-for="signature in signed" :key="signature.id" class="subtle">
        Signed {{ new Date(signature.signed_at).toLocaleString() }} <template v-if="signature.organization">for {{ signature.organization }}</template>
      </p>
      <form v-if="selected.kind === 'ccla' || !signed.length" class="agreement-form" @submit.prevent="sign">
        <template v-if="selected.kind === 'ccla'">
          <label for="organization">Organization</label>
          <input id="organization" v-model="organization" maxlength="256" required>
          <label class="checkbox"><input v-model="authority" type="checkbox" required> I confirm I am authorized to sign for this organization.</label>
        </template>
        <label class="checkbox"><input v-model="consent" type="checkbox" required> I have read and agree to this version of the agreement.</label>
        <GlButton category="primary" variant="confirm" type="submit" :disabled="!consent || saving || (selected.kind === 'ccla' && (!authority || !organization.trim()))">
          {{ saving ? 'Signing…' : 'Sign agreement' }}
        </GlButton>
      </form>
    </GlCard>
  </template>
</template>
