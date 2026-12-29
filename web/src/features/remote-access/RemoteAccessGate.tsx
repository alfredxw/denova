import { lazy, Suspense, type ReactNode, useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'

const QRCodeSVG = lazy(() => import('qrcode.react').then((m) => ({ default: m.QRCodeSVG })))
import { InlineErrorNotice } from '@/components/common/inline-error-notice'
import { LoadingState } from '@/components/common/LoadingState'
import { RemoteAccessLogin } from '@/components/RemoteAccessLogin'
import { Button } from '@/components/ui/button'
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { APIError } from '@/lib/api-client/client'
import { abortRemoteAccessProbe, createConnectionLink, logoutRemoteAccess, remoteAccessQuery } from './api'

const isUnauthorized = (e: unknown): e is APIError => e instanceof APIError && e.status === 401

export function RemoteAccessGate({ children }: { children: ReactNode }) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const auth = useQuery(remoteAccessQuery)
  const { refetch } = auth
  const [hasAuthenticated, setHasAuthenticated] = useState(false)
  const fetchingRef = useRef(auth.isFetching)
  fetchingRef.current = auth.isFetching

  if (auth.data?.authenticated && !hasAuthenticated) setHasAuthenticated(true)

  useEffect(() => {
    if (hasAuthenticated) return
    const shouldWatch = auth.isPending || (auth.isError && !isUnauthorized(auth.error))
    if (!shouldWatch) return
    let wasHidden = document.visibilityState === 'hidden'
    const restartProbe = (abortInFlight: boolean) => {
      if (document.visibilityState !== 'visible') return
      if (abortInFlight && fetchingRef.current) {
        abortRemoteAccessProbe()
        void Promise.all([
          client.cancelQueries({ queryKey: remoteAccessQuery.queryKey }),
          client.cancelQueries({ queryKey: ['remote-access-status'] }),
        ]).then(() => refetch())
        return
      }
      void refetch()
    }
    const onVisibility = () => {
      if (document.visibilityState === 'hidden') {
        wasHidden = true
        return
      }
      const resumedFromBackground = wasHidden
      wasHidden = false
      restartProbe(resumedFromBackground)
    }
    const onOnline = () => restartProbe(true)
    const onPageShow = () => restartProbe(true)
    document.addEventListener('visibilitychange', onVisibility)
    window.addEventListener('pageshow', onPageShow)
    window.addEventListener('online', onOnline)
    return () => {
      document.removeEventListener('visibilitychange', onVisibility)
      window.removeEventListener('pageshow', onPageShow)
      window.removeEventListener('online', onOnline)
    }
  }, [auth.error, auth.isError, auth.isPending, client, hasAuthenticated, refetch])
  useEffect(() => {
    const connectFromLink = () => { if (new URLSearchParams(window.location.hash.slice(1)).has('pair')) void refetch() }
    window.addEventListener('hashchange', connectFromLink); connectFromLink()
    return () => window.removeEventListener('hashchange', connectFromLink)
  }, [refetch])
  useEffect(() => { try { window.sessionStorage.removeItem('nova.remoteAccess.credentials') } catch { /* Storage may be unavailable. */ } }, [])

  // Keep the mounted workbench alive on mid-session 401s so unsaved editor/chat drafts survive re-authentication.
  if (hasAuthenticated) {
    const needsReauth = auth.data?.authenticated === false || isUnauthorized(auth.error)
    return (
      <>
        {children}
        {needsReauth && <RemoteAccessLogin key={auth.error?.message} mode="dialog" initialError={isUnauthorized(auth.error) ? auth.error.message : undefined} />}
      </>
    )
  }
  if (auth.data?.authenticated) return children
  if (auth.isPending) return <LoadingState data-nova-app-shell="true" label={t('remoteAccess.connecting')} />
  if (auth.error && !isUnauthorized(auth.error)) {
    return (
      <main data-nova-app-shell="true" className="flex min-h-dvh items-center justify-center bg-background p-4 text-foreground">
        <div className="flex w-full max-w-sm flex-col gap-4">
          <InlineErrorNotice title={t('remoteAccess.connectionFailed')} message={auth.error.message} />
          <Button onClick={() => void auth.refetch()} disabled={auth.isFetching}>{t('common.retry')}</Button>
        </div>
      </main>
    )
  }
  return <RemoteAccessLogin key={auth.error?.message} initialError={auth.error?.message} />
}

/** Local owners issue one-use links; remote browsers can retire their own login. */
export function RemoteAccessConnections() {
  const { t } = useTranslation(), { data } = useQuery(remoteAccessQuery)
  const [link, setLink] = useState(''), [busy, setBusy] = useState(false), [error, setError] = useState('')
  const run = async (label: string, fn: () => Promise<void>, resetBusy = true) => {
    setBusy(true); setError('')
    try { await fn(); if (resetBusy) setBusy(false) } catch (e) { console.warn(`[remote-access] ${label} failed`, e); setError((e as Error).message); setBusy(false) }
  }
  if (!data?.authenticated) return null
  return (
    <FieldGroup>
      {data.local && data.lan_url && (
        <>
          <Field>
            <FieldLabel htmlFor="remote-lan-url">{t('remoteAccess.lanAddress')}</FieldLabel>
            <Input id="remote-lan-url" value={data.lan_url} readOnly onFocus={e => e.target.select()} />
            <FieldDescription>{t('remoteAccess.lanAddressHint')}</FieldDescription>
            <Button type="button" variant="outline" disabled={busy} onClick={() => void run('Connection link', async () => setLink((await createConnectionLink()).url))}>{t(link ? 'remoteAccess.regenerateLink' : 'remoteAccess.createLink')}</Button>
            <FieldDescription>{t('remoteAccess.linkHint')}</FieldDescription>
          </Field>
          {link && (
            <Field>
              <Suspense fallback={<Skeleton className="h-60 w-60 self-center rounded-md" />}>
                <QRCodeSVG value={link} size={240} marginSize={4} level="M" title={t('remoteAccess.qrCode')} role="img" className="h-auto w-full max-w-60 self-center rounded-md" />
              </Suspense>
              <FieldDescription className="text-center">{t('remoteAccess.qrHint')}</FieldDescription>
              <FieldLabel htmlFor="remote-connection-link">{t('remoteAccess.connectionLink')}</FieldLabel>
              <Input id="remote-connection-link" value={link} readOnly onFocus={e => e.target.select()} />
              <FieldDescription>{t('remoteAccess.linkCopyHint')}</FieldDescription>
            </Field>
          )}
        </>
      )}
      {!data.local && <Field><Button type="button" variant="outline" disabled={busy} onClick={() => void run('Logout', logoutRemoteAccess, false)}>{t('remoteAccess.signOut')}</Button><FieldDescription>{t('remoteAccess.rememberHint')}</FieldDescription></Field>}
      <Field><FieldLabel>{t('remoteAccess.installTitle')}</FieldLabel><FieldDescription>{t('remoteAccess.installHint')}</FieldDescription></Field>
      {error && <FieldError>{error}</FieldError>}
    </FieldGroup>
  )
}
