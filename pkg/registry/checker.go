package registry

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/flant/k8s-image-availability-exporter/pkg/providers"
	"github.com/flant/k8s-image-availability-exporter/pkg/providers/k8s"
	"github.com/flant/k8s-image-availability-exporter/pkg/version"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/tools/cache"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/sirupsen/logrus"

	corev1 "k8s.io/api/core/v1"
	k8sapierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	appsv1informers "k8s.io/client-go/informers/apps/v1"
	batchv1informers "k8s.io/client-go/informers/batch/v1"
	corev1informers "k8s.io/client-go/informers/core/v1"

	"k8s.io/client-go/informers"

	"k8s.io/client-go/kubernetes"

	"github.com/flant/k8s-image-availability-exporter/pkg/store"
)

const (
	failedCheckBatchSize = 20
	checkBatchSize       = 50
)

type registryCheckerConfig struct {
	defaultRegistry string
	plainHTTP       bool
	mirrorsMap      map[string]string
}

type Checker struct {
	imageStore *store.ImageStore

	serviceAccountInformer corev1informers.ServiceAccountInformer
	namespacesInformer     corev1informers.NamespaceInformer
	deploymentsInformer    appsv1informers.DeploymentInformer
	statefulSetsInformer   appsv1informers.StatefulSetInformer
	daemonSetsInformer     appsv1informers.DaemonSetInformer
	cronJobsInformer       batchv1informers.CronJobInformer
	secretsInformer        corev1informers.SecretInformer

	controllerIndexers ControllerIndexers

	ignoredImagesRegex []regexp.Regexp
	allowedImagesRegex []regexp.Regexp

	registryTransport http.RoundTripper

	kubeClient kubernetes.Interface

	config registryCheckerConfig

	providerRegistry providers.ProviderRegistry

	limiter *registryLimiter
	pullers pullerCache
	after   func(time.Duration) <-chan time.Time
}

func NewChecker(
	stopCh <-chan struct{},
	kubeClient kubernetes.Interface,
	skipVerify bool,
	plainHTTP bool,
	caPths []string,
	forceCheckDisabledControllerKinds []string,
	ignoredImages []regexp.Regexp,
	allowedImages []regexp.Regexp,
	defaultRegistry string,
	namespaceLabel string,
	mirrorsMap map[string]string,
	amazonProvider providers.Provider,
	registryConcurrency int,
) *Checker {
	informerFactory := informers.NewSharedInformerFactory(kubeClient, time.Hour)

	customTransport := http.DefaultTransport.(*http.Transport).Clone()
	if skipVerify {
		customTransport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	} else if len(caPths) > 0 {
		rootCAs, _ := x509.SystemCertPool()
		if rootCAs == nil {
			rootCAs = x509.NewCertPool()
		}
		for _, caPath := range caPths {
			pemCerts, err := os.ReadFile(caPath)
			if err != nil {
				logrus.Fatalf("Failed to open file %q: %v", caPath, err)
			}
			if ok := rootCAs.AppendCertsFromPEM(pemCerts); !ok {
				logrus.Fatalf("Error parsing %q content as a PEM encoded certificate", caPath)
			}
		}
		customTransport.TLSClientConfig = &tls.Config{RootCAs: rootCAs}
	}

	roundTripper := transport.NewUserAgent(customTransport, fmt.Sprintf("k8s-image-availability-exporter/%s", version.Version))

	rc := &Checker{
		serviceAccountInformer: informerFactory.Core().V1().ServiceAccounts(),
		namespacesInformer:     informerFactory.Core().V1().Namespaces(),
		deploymentsInformer:    informerFactory.Apps().V1().Deployments(),
		statefulSetsInformer:   informerFactory.Apps().V1().StatefulSets(),
		daemonSetsInformer:     informerFactory.Apps().V1().DaemonSets(),
		cronJobsInformer:       informerFactory.Batch().V1().CronJobs(),
		secretsInformer:        informerFactory.Core().V1().Secrets(),

		ignoredImagesRegex: ignoredImages,
		allowedImagesRegex: allowedImages,

		registryTransport: roundTripper,
		limiter:           newRegistryLimiter(registryConcurrency),

		kubeClient: kubeClient,

		config: registryCheckerConfig{
			defaultRegistry: defaultRegistry,
			plainHTTP:       plainHTTP,
			mirrorsMap:      mirrorsMap,
		},
	}

	rc.imageStore = store.NewImageStore(rc.Check, checkBatchSize, failedCheckBatchSize)

	err := rc.namespacesInformer.Informer().AddIndexers(namespaceIndexers(namespaceLabel))
	if err != nil {
		panic(err)
	}
	rc.controllerIndexers.namespaceIndexer = rc.namespacesInformer.Informer().GetIndexer()
	// Workloads skipped before their namespace was known or labeled.
	_, _ = rc.namespacesInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			rc.reconcileNamespace(obj.(*corev1.Namespace).Name)
		},
		UpdateFunc: func(_, newObj interface{}) {
			rc.reconcileNamespace(newObj.(*corev1.Namespace).Name)
		},
	})

	if err != nil {
		panic(err)
	}
	rc.controllerIndexers.serviceAccountIndexer = rc.serviceAccountInformer.Informer().GetIndexer()

	_, _ = rc.deploymentsInformer.Informer().AddEventHandlerWithResyncPeriod(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			rc.reconcile(obj)
		},
		UpdateFunc: func(_, newObj interface{}) {
			rc.reconcile(newObj)
		},
		DeleteFunc: func(obj interface{}) {
			rc.reconcile(obj)
		},
	}, time.Minute)
	err = rc.deploymentsInformer.Informer().AddIndexers(imageIndexers)
	if err != nil {
		panic(err)
	}
	err = rc.deploymentsInformer.Informer().SetTransform(getImagesFromDeployment)
	if err != nil {
		panic(err)
	}
	rc.controllerIndexers.deploymentIndexer = rc.deploymentsInformer.Informer().GetIndexer()

	_, _ = rc.statefulSetsInformer.Informer().AddEventHandlerWithResyncPeriod(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			rc.reconcile(obj)
		},
		UpdateFunc: func(_, newObj interface{}) {
			rc.reconcile(newObj)
		},
		DeleteFunc: func(obj interface{}) {
			rc.reconcile(obj)
		},
	}, time.Minute)
	err = rc.statefulSetsInformer.Informer().AddIndexers(imageIndexers)
	if err != nil {
		panic(err)
	}
	err = rc.statefulSetsInformer.Informer().SetTransform(getImagesFromStatefulSet)
	if err != nil {
		panic(err)
	}
	rc.controllerIndexers.statefulSetIndexer = rc.statefulSetsInformer.Informer().GetIndexer()

	_, _ = rc.daemonSetsInformer.Informer().AddEventHandlerWithResyncPeriod(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			rc.reconcile(obj)
		},
		UpdateFunc: func(_, newObj interface{}) {
			rc.reconcile(newObj)
		},
		DeleteFunc: func(obj interface{}) {
			rc.reconcile(obj)
		},
	}, time.Minute)
	err = rc.daemonSetsInformer.Informer().AddIndexers(imageIndexers)
	if err != nil {
		panic(err)
	}
	err = rc.daemonSetsInformer.Informer().SetTransform(getImagesFromDaemonSet)
	if err != nil {
		panic(err)
	}
	rc.controllerIndexers.daemonSetIndexer = rc.daemonSetsInformer.Informer().GetIndexer()

	_, _ = rc.cronJobsInformer.Informer().AddEventHandlerWithResyncPeriod(cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			rc.reconcile(obj)
		},
		UpdateFunc: func(_, newObj interface{}) {
			rc.reconcile(newObj)
		},
		DeleteFunc: func(obj interface{}) {
			rc.reconcile(obj)
		},
	}, time.Minute)
	err = rc.cronJobsInformer.Informer().AddIndexers(imageIndexers)
	if err != nil {
		panic(err)
	}
	err = rc.cronJobsInformer.Informer().SetTransform(getImagesFromCronJob)
	if err != nil {
		panic(err)
	}
	rc.controllerIndexers.cronJobIndexer = rc.cronJobsInformer.Informer().GetIndexer()

	secretIndexer, err := newSecretIndexer(context.Background(), kubeClient, rc.secretsInformer)
	if err != nil {
		logrus.Fatal(err.Error())
	}
	rc.controllerIndexers.secretIndexer = secretIndexer

	rc.controllerIndexers.forceCheckDisabledControllerKinds = forceCheckDisabledControllerKinds

	informerFactory.Start(stopCh)
	logrus.Info("Waiting for cache sync")
	for informerType, synced := range informerFactory.WaitForCacheSync(stopCh) {
		if !synced {
			logrus.Fatalf("Cache of %v is not synced", informerType)
		}
	}
	logrus.Info("Caches populated successfully")

	// Handlers are asynchronous: queue every image for the first pass.
	for _, indexer := range []cache.Indexer{
		rc.controllerIndexers.deploymentIndexer,
		rc.controllerIndexers.statefulSetIndexer,
		rc.controllerIndexers.daemonSetIndexer,
		rc.controllerIndexers.cronJobIndexer,
	} {
		for _, obj := range indexer.List() {
			rc.reconcile(obj)
		}
	}

	rc.imageStore.RunGC(rc.controllerIndexers.GetContainerInfosForImage)
	chain := []providers.Provider{k8s.NewProvider(rc.controllerIndexers.GetImagePullSecrets)}
	if amazonProvider != nil {
		chain = append(chain, amazonProvider)
	}
	registry := providers.NewProviderChain(chain...)
	rc.providerRegistry = registry

	return rc
}

// newSecretIndexer returns nil if Secrets can't be listed: an informer without access
// never syncs and WaitForCacheSync would block forever.
func newSecretIndexer(ctx context.Context, kubeClient kubernetes.Interface, secretsInformer corev1informers.SecretInformer) (cache.Indexer, error) {
	_, err := kubeClient.CoreV1().Secrets(metav1.NamespaceDefault).List(ctx, metav1.ListOptions{ResourceVersion: "0", Limit: 1})

	var status k8sapierrors.APIStatus
	switch {
	case err == nil:
		informer := secretsInformer.Informer()
		if err := informer.SetTransform(keepOnlyPullSecretData); err != nil {
			return nil, err
		}
		return informer.GetIndexer(), nil
	case k8sapierrors.IsUnauthorized(err) || k8sapierrors.IsForbidden(err):
		logrus.Warn("The provided ServiceAccount is not able to list secrets. The check for images in private registries requires 'spec.imagePullSecrets' to be configured correctly.")
		return nil, nil
	case errors.As(err, &status):
		logrus.WithFields(logrus.Fields{
			"error_message": status.Status().Message,
		}).Error("Error trying to list secrets, image pull secrets will not be used")
		return nil, nil
	default:
		return nil, fmt.Errorf("listing secrets: %w", err)
	}
}

// keepOnlyPullSecretData drops the data of Secrets that cannot be image pull secrets.
func keepOnlyPullSecretData(obj interface{}) (interface{}, error) {
	secret, ok := obj.(*corev1.Secret)
	if !ok || secret.Type == corev1.SecretTypeDockerConfigJson || secret.Type == corev1.SecretTypeDockercfg {
		return obj, nil
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:            secret.Name,
			Namespace:       secret.Namespace,
			UID:             secret.UID,
			ResourceVersion: secret.ResourceVersion,
		},
		Type: secret.Type,
	}, nil
}

// Collect implements prometheus.Collector.
func (rc *Checker) Collect(ch chan<- prometheus.Metric) {
	metrics := rc.imageStore.ExtractMetrics()

	for _, m := range metrics {
		ch <- m
	}
}

// Describe implements prometheus.Collector.
func (rc *Checker) Describe(_ chan<- *prometheus.Desc) {}

// Run checks all images once per interval in batches spread evenly over it; onBatch is called after each batch.
func (rc *Checker) Run(stop <-chan struct{}, interval time.Duration, onBatch func()) {
	for {
		passStart := time.Now()
		images, ok := rc.runPass(stop, interval, onBatch)
		if !ok {
			return
		}
		if took := time.Since(passStart); took > interval+interval/10 {
			logrus.Warnf("Checking %d images took %s, which is longer than the check interval of %s",
				images, took.Round(time.Second), interval)
		}
	}
}

func (rc *Checker) wait(d time.Duration) <-chan time.Time {
	if rc.after != nil {
		return rc.after(d)
	}
	return time.After(d)
}

// runPass checks every queued image once; ok is false when stopped.
func (rc *Checker) runPass(stop <-chan struct{}, interval time.Duration, onBatch func()) (images int, ok bool) {
	rc.pullers.dropUnused()
	plan := rc.imageStore.StartPass()
	batchInterval := interval / time.Duration(plan.Batches)

	for i := range plan.Batches {
		batchStart := time.Now()
		rc.imageStore.Check(plan.Batch(i))
		onBatch()

		select {
		case <-stop:
			return plan.Normal + plan.Failed, false
		case <-rc.wait(time.Until(batchStart.Add(batchInterval))):
		}
	}
	return plan.Normal + plan.Failed, true
}

func (rc *Checker) reconcileNamespace(namespace string) {
	for _, indexer := range []cache.Indexer{
		rc.controllerIndexers.deploymentIndexer,
		rc.controllerIndexers.statefulSetIndexer,
		rc.controllerIndexers.daemonSetIndexer,
		rc.controllerIndexers.cronJobIndexer,
	} {
		objs, err := indexer.ByIndex(cache.NamespaceIndex, namespace)
		if err != nil {
			logrus.WithError(err).Error("Listing workloads of namespace ", namespace)
			continue
		}
		for _, obj := range objs {
			rc.reconcile(obj)
		}
	}
}

func (rc *Checker) reconcile(obj interface{}) {
	cis := getCis(obj)

imagesLoop:
	for _, image := range cis.containerToImages {
		for _, allowedImagesRegex := range rc.allowedImagesRegex {
			if !allowedImagesRegex.MatchString(image) {
				continue imagesLoop
			}
		}

		for _, ignoredImageRegex := range rc.ignoredImagesRegex {
			if ignoredImageRegex.MatchString(image) {
				continue imagesLoop
			}
		}

		containerInfos := rc.controllerIndexers.GetContainerInfosForImage(image)

		rc.imageStore.ReconcileImage(image, containerInfos)
	}
}

func (rc *Checker) Check(imageName string) store.AvailabilityMode {
	keyChain, err := rc.providerRegistry.GetAuthKeychain(imageName)
	if err != nil {
		logrus.Warn("error while getting keychain for: ", err)
		return store.AuthnFailure
	}
	log := logrus.WithField("image_name", imageName)
	return rc.checkImageAvailability(log, imageName, keyChain)
}

func applyMirror(originalImage string, mirrors map[string]string) string {
	for originalRepo, mirrorRepo := range mirrors {
		if strings.HasPrefix(originalImage, originalRepo) {
			return strings.Replace(originalImage, originalRepo, mirrorRepo, 1)
		}
	}

	return originalImage
}

func (rc *Checker) checkImageAvailability(log *logrus.Entry, imageName string, kc authn.Keychain) (availMode store.AvailabilityMode) {
	defaultRegistry := rc.config.defaultRegistry
	if len(rc.config.mirrorsMap) > 0 {
		defaultRegistry = applyMirror(rc.config.defaultRegistry, rc.config.mirrorsMap)
		imageName = applyMirror(imageName, rc.config.mirrorsMap)
	}

	ref, err := parseImageName(imageName, defaultRegistry, rc.config.plainHTTP)
	if err != nil {
		return checkImageNameParseErr(log, err)
	}

	defer rc.limiter.acquire(ref.Context().RegistryStr())()

	imgErr := wait.ExponentialBackoff(wait.Backoff{
		Duration: time.Second,
		Factor:   2,
		Steps:    2,
	}, func() (bool, error) {
		var err error
		availMode, err = rc.check(ref, kc)

		return availMode == store.Available, err
	})

	if availMode != store.Available {
		log.WithField("availability_mode", availMode.String()).Error(imgErr)
	}

	return
}

func checkImageNameParseErr(log *logrus.Entry, err error) store.AvailabilityMode {
	var parseErr *name.ErrBadName
	if errors.As(err, &parseErr) {
		log.WithField("availability_mode", store.BadImageName.String()).Error(err)
		return store.BadImageName
	}

	log.WithField("availability_mode", store.UnknownError.String()).Error(err)
	return store.UnknownError
}

func parseImageName(image string, defaultRegistry string, plainHTTP bool) (name.Reference, error) {
	var (
		ref name.Reference
		err error
	)

	opts := make([]name.Option, 0)
	// Fallback to http scheme by default. See:
	//  go-containerregistry https://github.com/jonjohnsonjr/go-containerregistry/blob/2a0d58f7c5f77f2a03c2a0cda47fc6da26ac1564/pkg/v1/remote/transport/schemer.go#L35-L44
	if plainHTTP {
		opts = append(opts, name.Insecure)
	}

	if len(defaultRegistry) > 0 {
		opts = append(opts, name.WithDefaultRegistry(defaultRegistry))
	}

	ref, err = name.ParseReference(image, opts...)
	if err != nil {
		return nil, err
	}

	return ref, nil
}

func (rc *Checker) check(ref name.Reference, kc authn.Keychain) (store.AvailabilityMode, error) {

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Fallback to default keychain if image is not found in the provided one.
	// This is a behavior that is close to what CRI does. Because, there is maybe an image pull secret, but with
	// the wrong credentials. Yet, the image may be available with the default keychain.
	if kc != nil {
		kc = authn.NewMultiKeychain(kc, authn.DefaultKeychain)
	} else {
		kc = authn.DefaultKeychain
	}

	imgErr := rc.pullers.head(ctx, ref, kc, rc.registryTransport)

	var availMode store.AvailabilityMode
	if IsAbsent(imgErr) {
		availMode = store.Absent
	} else if IsAuthnFail(imgErr) {
		availMode = store.AuthnFailure
	} else if IsAuthzFail(imgErr) {
		availMode = store.AuthzFailure
	} else if IsRegistryUnavailable(imgErr) {
		availMode = store.RegistryUnavailable
	} else if IsOldRegistry(imgErr) {
		availMode = store.Available
	} else if imgErr != nil {
		availMode = store.UnknownError
	}

	return availMode, imgErr
}
