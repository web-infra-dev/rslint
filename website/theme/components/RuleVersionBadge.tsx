import React from 'react';
import { useI18n } from '@rspress/core/runtime';
import { Badge } from '@components/ui/badge';

export interface RuleVersionBadgeProps {
  introducedIn?: string | null;
  /** Force English labels (used on untranslated rule detail pages). */
  lang?: 'en';
}

export const RuleVersionBadge: React.FC<RuleVersionBadgeProps> = ({
  introducedIn,
  lang,
}) => {
  const t = useI18n<typeof import('i18n')>();
  const forceEn = lang === 'en';

  if (!introducedIn) {
    return (
      <Badge
        variant="unreleased"
        title={
          forceEn
            ? 'This rule has not been assigned to an rslint release yet'
            : t('ruleVersionUnreleasedTitle')
        }
      >
        {forceEn ? 'Unreleased' : t('ruleVersionUnreleased')}
      </Badge>
    );
  }

  return (
    <a
      href={`https://github.com/web-infra-dev/rslint/releases/tag/v${introducedIn}`}
      target="_blank"
      rel="noreferrer"
      className="group"
      title={
        forceEn
          ? `View the rslint v${introducedIn} release`
          : `${t('ruleVersionReleaseTitlePrefix')}${introducedIn}${t('ruleVersionReleaseTitleSuffix')}`
      }
    >
      <Badge
        variant="version"
        className="underline-offset-2 group-hover:underline"
      >
        {forceEn ? 'Added in v' : t('ruleVersionAddedIn')}
        {introducedIn}
      </Badge>
    </a>
  );
};

export default RuleVersionBadge;
