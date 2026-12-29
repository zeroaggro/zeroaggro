<script setup lang="ts">
/**
 * How to set up a sink that runs on the relay, not in Cloud (approved mockup
 * docs/mockups/zeroaggro-sinks.html, relayExplainer()): Home Assistant notifications (#147) or
 * "something on your network" (a private address Cloud refuses). Read-only: no form, no API
 * call. Cloud stores nothing about these sinks, so this page
 * shows the relay config to write, with the real keys the relay reads.
 */
import { computed } from 'vue';
import { type RelayExplainerTarget, relaySinkSnippet, sinkTypeInfo } from '../../domain/sinks';
import Icon from '../Icon.vue';

const props = defineProps<{
  target: RelayExplainerTarget;
  projectName: string;
  /** The project's saved relay URL; null when none or unknown (Cloud does not send it yet). */
  relayUrl: string | null;
}>();

const ha = computed(() => props.target === 'homeassistant');
const caps = computed(() => (ha.value ? sinkTypeInfo('homeassistant').caps : []));
const snippet = computed(() => relaySinkSnippet(props.target));
const testCommand = computed(() => `zeroaggro-relay -config relay.json -test-sink ${ha.value ? 'home_assistant:ha' : 'ntfy:phones'}`);
</script>

<template>
  <div data-testid="relay-explainer" :data-target="target">
    <div v-if="caps.length" class="caps mb-3">
      <span v-for="c in caps" :key="c.label" class="cap" :class="{ good: c.good }"><Icon :name="c.good ? 'check' : 'arrow'" />{{ c.label }}</span>
      <span class="cap relay"><Icon name="lan" />Relay only</span>
    </div>
    <p v-if="ha" class="hint relay-lede">
      Home Assistant notifications run on your relay. They can reuse the relay’s Home Assistant connection, so <b>the long-lived token never leaves your network</b> and is
      never typed into this page.
    </p>
    <p v-else class="hint relay-lede">
      Cloud only delivers to public addresses: it refuses private, loopback and link-local targets. Something on your network is delivered by your relay instead, and
      <b>its URL and token never reach Cloud</b>.
    </p>

    <div class="relay-what">
      <div><b><Icon name="cloud" />Cloud stores</b>Nothing about this sink: no URL, no token, no settings.</div>
      <div class="home">
        <b><Icon name="shield" />Your relay stores</b>The sink in its config file.
        {{ ha ? 'It reuses the token of the relay’s Home Assistant collector, or reads its own from a file or environment variable.' : 'Each secret is a file or environment reference.' }}
      </div>
    </div>

    <div v-if="!relayUrl" class="iwarn mb-4" data-testid="relay-none">
      <Icon name="warn" /><span
        ><b>This needs a relay.</b> If {{ projectName }} has none yet, install <span class="mono">zeroaggro-relay</span> in that network (Docker, LXC or a Windows service)
        and attach it to this project first.</span
      >
    </div>

    <ol class="steps">
      <li>
        <b>Add the sink to the relay config</b>
        <p>In the relay’s config file (<span class="mono">relay.json</span>), under <span class="mono">sinks</span>:</p>
        <pre class="code" data-testid="relay-snippet">{{ snippet }}</pre>
      </li>
      <li v-if="ha">
        <b>Point it at Home Assistant</b>
        <p>
          <span class="mono">collector</span> is the <span class="mono">id</span> of the relay’s Home Assistant collector: the sink reuses its URL and token. Without one, give
          the sink its own <span class="mono">url</span> and <span class="mono">token_file</span> or <span class="mono">token_env</span> instead. An inline token is refused.
        </p>
        <p>
          <span class="mono">notify_service</span> is optional: set it to your phone’s <span class="mono">notify.mobile_app_*</span> service to also get a push for critical
          issues. Without it, the sink only shows persistent notifications.
        </p>
      </li>
      <li v-else>
        <b>Put the token in a file only the relay can read</b>
        <p>
          Secrets are never written inline: here use <span class="mono">token_file</span> or <span class="mono">token_env</span>. Other kinds name their secret
          differently (Gotify <span class="mono">app_token_file</span>, webhooks <span class="mono">secret_file</span>, email <span class="mono">password_file</span>,
          Telegram <span class="mono">bot_token_file</span>, each also as <span class="mono">*_env</span>); the relay’s operations guide lists each kind’s keys.
        </p>
      </li>
      <li>
        <b>Restart the relay, then test the sink</b>
        <p>
          Run <span class="mono" data-testid="relay-test-cmd">{{ testCommand }}</span> on the relay host, with your config’s path and the relay service’s environment
          (every <span class="mono">*_env</span> variable set): it sends one test<template v-if="ha">, plus one test push when <span class="mono">notify_service</span> is
            set,</template> and prints <span class="mono">ok</span> or the error kind. Delivery failures show in the relay log and on the relay’s own Sinks page.
        </p>
      </li>
    </ol>
  </div>
</template>
