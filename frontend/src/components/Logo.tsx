interface LogoProps {
  className?: string;
}

export function Logo({ className }: LogoProps) {
  return <img src="/comicfun.svg" alt="ComicFun" className={className} />;
}
