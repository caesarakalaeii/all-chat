import path from 'node:path'
import { fileURLToPath } from 'node:url'

import { defineConfig } from 'vitest/config'

import { storybookTest } from '@storybook/addon-vitest/vitest-plugin'

import { playwright } from '@vitest/browser-playwright'

const dirname =
  typeof __dirname !== 'undefined' ? __dirname : path.dirname(fileURLToPath(import.meta.url))

// More info at: https://storybook.js.org/docs/next/writing-tests/integrations/vitest-addon
export default defineConfig({
  test: {
    projects: [
      {
        // Unit tests project (non-browser, fast)
        test: {
          name: 'unit',
          environment: 'node',
          // React reads process.env.NODE_ENV at import time to choose its
          // development or production build, and the production build has no
          // React.act — which @testing-library/react calls on every render and
          // cleanup. A shell exporting NODE_ENV=production therefore fails
          // every component test on "React.act is not a function". The gates
          // and the devShell both export it (see .npmrc, which exists for the
          // same reason on the `npm ci` side), so pin it for the run.
          env: { NODE_ENV: 'test' },
          include: ['src/**/__tests__/**/*.test.ts', 'src/**/__tests__/**/*.test.tsx'],
          // *.browser.test.ts(x) belongs to the browser project below: the
          // plain glob above matches the infix, and importing
          // vitest/browser in the node pool throws.
          exclude: [
            'src/**/__tests__/**/*.browser.test.ts',
            'src/**/__tests__/**/*.browser.test.tsx',
          ],
          alias: {
            '@': path.join(dirname, 'src'),
            'next/font/google': path.join(dirname, 'src/__tests__/__mocks__/next-font-google.ts'),
          },
        },
      },
      {
        extends: true,
        plugins: [
          // The plugin will run tests for the stories defined in your Storybook config
          // See options at: https://storybook.js.org/docs/next/writing-tests/integrations/vitest-addon#storybooktest
          storybookTest({ configDir: path.join(dirname, '.storybook') }),
        ],
        test: {
          name: 'storybook',
          browser: {
            enabled: true,
            headless: true,
            provider: playwright({}),
            instances: [{ browser: 'chromium' }],
          },
          setupFiles: ['.storybook/vitest.setup.ts'],
        },
      },
      {
        extends: true,
        test: {
          name: 'browser',
          browser: {
            enabled: true,
            headless: true,
            provider: playwright({}),
            instances: [{ browser: 'chromium' }],
          },
          include: [
            'src/**/__tests__/**/*.browser.test.ts',
            'src/**/__tests__/**/*.browser.test.tsx',
          ],
          // Same alias as the unit project: a browser test importing `@/…`
          // must resolve without depending on which project runs it.
          alias: {
            '@': path.join(dirname, 'src'),
          },
        },
      },
    ],
  },
})
