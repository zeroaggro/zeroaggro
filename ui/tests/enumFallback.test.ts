import { mount } from '@vue/test-utils';
import { describe, expect, it } from 'vitest';
import type { Severity } from '../src/api/types';
import Icon from '../src/components/Icon.vue';
import { ICONS, type IconName } from '../src/components/icons';
import { projectIcon } from '../src/domain/project';
import { countBySeverity, severityKey, sortBySeverity, worstSeverity } from '../src/domain/severity';

const odd = 'catastrophic' as Severity;

describe('unknown enum values from the API', () => {
  it('treats an unknown severity as info in every lookup', () => {
    expect(severityKey(odd)).toBe('info');
    expect(countBySeverity([{ severity: odd }, { severity: 'warn' }])).toEqual({ critical: 0, warn: 1, info: 1 });
    expect(worstSeverity([{ severity: odd }])).toBe('info');
    expect(worstSeverity([{ severity: odd }, { severity: 'critical' }])).toBe('critical');
    expect(sortBySeverity([{ severity: odd }, { severity: 'critical' }]).map((i) => i.severity)).toEqual(['critical', odd]);
  });

  it('falls back to the grid icon for an unknown project icon', () => {
    expect(projectIcon({ ui_meta: { icon: 'rocket' as never } })).toBe('grid');
    expect(projectIcon({})).toBe('grid');
    expect(projectIcon({ ui_meta: { icon: 'home' } })).toBe('ha');
  });

  it('renders a neutral icon for an unknown icon name', () => {
    const w = mount(Icon, { props: { name: 'no-such-icon' as IconName } });
    expect(w.find('svg').attributes('viewBox')).toBe(ICONS.issues[0]);
  });
});
