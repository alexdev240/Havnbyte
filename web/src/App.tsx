export function App() {
  return (
    <main className="flex min-h-screen items-center justify-center bg-canvas px-4">
      <div className="flex max-w-md flex-col items-center rounded-xl border border-border-subtle bg-surface p-8 text-center">
        <img src="/logo-64.png" alt="Havnbyte" width={48} height={48} className="mb-4" />
        <h1 className="text-2xl font-semibold tracking-tight text-text-primary">Havnbyte</h1>
        <p className="mt-2 text-sm text-text-secondary">
          A self-hosted S3 gateway for Google Drive.
        </p>
      </div>
    </main>
  );
}
