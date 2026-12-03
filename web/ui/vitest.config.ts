import react from '@vitejs/plugin-react';
import { defineConfig } from 'vitest/config';

// The UI's own test runner. The cases render components into a DOM and stub
// the registry reads they issue, which is what drives the surfaces through
// the UI's own API calls rather than through a constructed request.
export default defineConfig({
  plugins: [react()],
  // A case may read a source it mirrors, which lives outside the UI's root:
  // the panel states the next step `podium layer show` prints, and the case
  // compares the two tables; the UI links attestation codes to sections of
  // the troubleshooting page, which a case reads for their anchors and rows;
  // the dialogs' Trust section answers a requirements file as the registry
  // does, which a case checks against the cases pkg/layer runs; and the
  // artifact address writes a layer in the canonical encoding, which a case
  // checks against the vectors pkg/version runs.
  // Only those directories are admitted, and only to the test runner; the
  // bundle's own build config admits nothing outside.
  server: {
    fs: {
      allow: ['.', '../../cmd/podium', '../../docs/signing-and-attestation', '../../pkg/layer/testdata', '../../pkg/version/testdata'],
    },
  },
  test: {
    environment: 'jsdom',
    // The stylesheet is processed and injected into the test document, so a
    // case can assert a layout rule the surfaces depend on against the CSS
    // the bundle ships rather than against a class name.
    css: true,
    include: ['src/**/*.test.ts', 'src/**/*.test.tsx'],
    restoreMocks: true,
    // The Testing Library wait timeout and the wait wrapper every case shares.
    setupFiles: ['src/test-setup.ts'],
    // A case can hold several waits, and the setup file lets each run to five
    // seconds on a loaded runner. The case timeout stays above that sum, so a
    // case reports the wait that failed rather than the runner's own timeout.
    testTimeout: 20000,
  },
});
