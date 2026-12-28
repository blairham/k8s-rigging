// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package render

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	spec "github.com/blairham/stack-spec/stack"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/k8s-rigging/identity"
	"github.com/blairham/k8s-rigging/secret"
	"github.com/blairham/k8s-rigging/stack"
)

// The defaults render fills in. They are part of the plan's contract: a
// change rolls running pods.
const (
	defaultTimeout     = 5 * time.Minute
	defaultJobTimeout  = 10 * time.Minute
	jobTimeoutMargin   = time.Minute
	defaultStorageSize = "1Gi"
)

// svcRender is one service being rendered.
type svcRender struct {
	r       *renderer
	labels  map[string]string
	path    string
	volumes []corev1.Volume
	mounts  []corev1.VolumeMount
	claims  []corev1.PersistentVolumeClaim
	pvcs    []runtime.Object // objects the workload needs first: claims, the files ConfigMap
	secrets []string
	svc     stack.ResolvedService
	// own are the file mounts of one init or sidecar container, by name.
	own map[string][]corev1.VolumeMount
}

// service renders one service's unit, or returns nil after recording why
// it cannot.
func (r *renderer) service(svc stack.ResolvedService) *Unit {
	s := &svcRender{r: r, svc: svc, path: "services." + svc.Name}
	s.labels = r.id.Labels(r.spec.Env)
	s.labels[r.id.ServiceLabel()] = svc.Name
	s.labels[r.id.LevelLabel()] = strconv.Itoa(svc.Level)
	// The recommended label, which tools that know nothing of the identity
	// select a service's pods by.
	s.labels[nameLabel] = svc.Name
	s.labels[instanceLabel] = r.spec.Env.Name
	before := len(r.problems)

	container := s.container()
	pod := s.podTemplate(container)
	var objs []runtime.Object
	objs = append(objs, s.leaseObjects()...)
	objs = append(objs, s.pvcs...)
	if svcObj := s.serviceObject(); svcObj != nil {
		objs = append(objs, svcObj)
	}
	u := &Unit{name: svc.Name, service: svc.Name, level: svc.Level, timeout: defaultTimeout}
	switch svc.Settings.Kind {
	case stack.StatefulSet:
		objs = append(objs, s.statefulSet(pod))
		u.readiness = ReadyRollout
	case stack.Job:
		objs = append(objs, s.job(pod))
		u.readiness, u.rerunnable = ReadyComplete, true
		u.timeout = defaultJobTimeout
		if js := svc.Settings.Job; js != nil && js.ActiveDeadline > 0 {
			u.timeout = js.ActiveDeadline + jobTimeoutMargin
		}
	default:
		objs = append(objs, s.deployment(pod))
		u.readiness = ReadyRollout
	}
	if ing := s.ingress(); ing != nil {
		objs = append(objs, ing)
	}
	if len(r.problems) > before {
		return nil
	}
	for _, o := range objs {
		uo, err := toUnstructured(o)
		if err != nil {
			r.errorf(s.path, "%v", err)
			return nil
		}
		u.objects = append(u.objects, uo)
	}
	return u
}

func (s *svcRender) meta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:      name,
		Namespace: cmp.Or(s.svc.Namespace, s.r.spec.Namespace),
		Labels:    maps.Clone(s.labels),
	}
}

// objectMeta is meta for the service's workload and its Service, which
// carry the service's annotations.
func (s *svcRender) objectMeta() metav1.ObjectMeta {
	m := s.meta(s.svc.Name)
	m.Annotations = maps.Clone(s.svc.Settings.Annotations)
	return m
}

func (s *svcRender) container() corev1.Container {
	m := s.svc.Model
	c := corev1.Container{
		Name:  cmp.Or(s.svc.Settings.ContainerName, s.svc.Name),
		Image: s.r.image(s.svc),
		// A shell-string command runs through /bin/sh -c.
		Command: m.Entrypoint.Argv(),
		Args:    m.Command.Argv(),
	}
	if c.Image == "" {
		s.r.errorf(s.path+".build", "no image was built for the service")
	}
	c.ImagePullPolicy = s.r.pullPolicy(c.Image)
	for _, k := range slices.Sorted(maps.Keys(s.svc.Environment)) {
		c.Env = append(c.Env, corev1.EnvVar{Name: k, Value: s.svc.Environment[k]})
	}
	s.secretRefs(&c)
	slices.SortFunc(c.Env, func(a, b corev1.EnvVar) int { return strings.Compare(a.Name, b.Name) })
	c.Env = append(s.podFieldEnv(), c.Env...)
	for _, p := range s.svc.Ports {
		// A port a sidecar declares is the sidecar's: it is the process
		// listening there, and two containers of one pod declaring a port
		// makes it look as though either could serve it.
		if s.sidecarPort(p.Port) {
			continue
		}
		c.Ports = append(c.Ports, corev1.ContainerPort{
			Name:          p.Port.Name,
			ContainerPort: int32(p.Port.Container),
			Protocol:      protocol(p.Port), //nolint:gosec // a validated port
		})
	}
	c.Resources = s.resources(s.svc.Model.Resources, s.path)
	if e := s.svc.Settings.EphemeralStorage; e != nil {
		for list, q := range map[*corev1.ResourceList]resource.Quantity{&c.Resources.Requests: e.Request, &c.Resources.Limits: e.Limit} {
			if q.IsZero() {
				continue
			}
			if *list == nil {
				*list = corev1.ResourceList{}
			}
			(*list)[corev1.ResourceEphemeralStorage] = q
		}
	}
	c.ReadinessProbe = probe(s.svc.Model.Readiness)
	s.storage()
	s.files()
	s.namespaceOnly()
	c.VolumeMounts = s.mounts
	c.SecurityContext = s.containerSecurity()
	return c
}

// serviceAccountDir is where Kubernetes mounts a pod's API credentials.
const serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// apiToken reports whether the pod mounts its API credentials.
func (s *svcRender) apiToken() bool {
	return s.svc.Settings.ServiceAccountToken || s.svc.Settings.Leases.Grants()
}

// namespaceOnly gives a pod without API credentials its namespace file, at
// the path the credentials would have had: programs commonly read their
// namespace from there, and only the token itself is withheld.
func (s *svcRender) namespaceOnly() {
	if s.apiToken() {
		return
	}
	const vol = "serviceaccount-namespace"
	s.volumes = append(s.volumes, corev1.Volume{Name: vol, VolumeSource: corev1.VolumeSource{
		Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{
			DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{{
				Path: "namespace", FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"},
			}}},
		}}},
	}})
	s.mounts = append(s.mounts, corev1.VolumeMount{Name: vol, MountPath: serviceAccountDir, ReadOnly: true})
}

// containerSecurity is every container's hardening: no gaining privileges
// through a setuid binary.
func (s *svcRender) containerSecurity() *corev1.SecurityContext {
	if s.svc.Settings.RelaxedSecurity {
		return nil
	}
	no := false
	return &corev1.SecurityContext{AllowPrivilegeEscalation: &no}
}

// claimed reports whether a pod volume is one of the service's claims.
func (s *svcRender) claimed(name string) bool {
	if slices.ContainsFunc(s.claims, func(c corev1.PersistentVolumeClaim) bool { return c.Name == name }) {
		return true
	}
	return slices.ContainsFunc(s.volumes, func(v corev1.Volume) bool {
		return v.Name == name && v.PersistentVolumeClaim != nil
	})
}

// pullPolicy is how a container gets ref: never pulled when the caller
// loaded it onto the nodes, always when its tag is pushed again, otherwise
// pulled when the node lacks it.
func (r *renderer) pullPolicy(ref string) corev1.PullPolicy {
	switch {
	case slices.Contains(r.in.Loaded, ref):
		return corev1.PullNever
	case slices.Contains(r.in.Repushed, ref):
		return corev1.PullAlways
	}
	return corev1.PullIfNotPresent
}

// extraContainer renders an init or sidecar container beside main: it runs
// main's image unless it names its own, starts from main's environment with
// its own values set over it, and mounts what main mounts. Its ports,
// podFieldEnv is the pod's fields as environment variables, sorted by name.
// They lead a container's environment, because Kubernetes expands $(NAME)
// only to a variable defined before the one that refers to it.
func (s *svcRender) podFieldEnv() []corev1.EnvVar {
	fields := s.svc.Settings.PodFields
	env := make([]corev1.EnvVar, 0, len(fields))
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		env = append(env, corev1.EnvVar{Name: k, ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: string(fields[k])},
		}})
	}
	return env
}

// readiness and resources are its own, never main's.
func (s *svcRender) extraContainer(x stack.Container, main corev1.Container, field string) corev1.Container {
	c := corev1.Container{
		Name:         x.Name,
		Image:        main.Image,
		Command:      slices.Clone(x.Entrypoint),
		Args:         slices.Clone(x.Command),
		VolumeMounts: slices.Concat(main.VolumeMounts, s.own[x.Name]),
	}
	if strings.HasPrefix(field, "sidecars") && !x.SharedStorage {
		c.VolumeMounts = slices.DeleteFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool { return s.claimed(m.Name) })
	}
	c.SecurityContext = s.containerSecurity()
	if x.Image != "" {
		c.Image = x.Image
	}
	c.ImagePullPolicy = s.r.pullPolicy(c.Image)
	for i := range main.Env {
		_, field := s.svc.Settings.PodFields[main.Env[i].Name]
		if _, over := x.Environment[main.Env[i].Name]; !over && !field && !x.OwnEnvironment {
			c.Env = append(c.Env, *main.Env[i].DeepCopy())
		}
	}
	for k, v := range x.Environment {
		c.Env = append(c.Env, corev1.EnvVar{Name: k, Value: v})
	}
	slices.SortFunc(c.Env, func(a, b corev1.EnvVar) int { return strings.Compare(a.Name, b.Name) })
	c.Env = append(s.podFieldEnv(), c.Env...)
	for _, p := range x.Ports {
		c.Ports = append(c.Ports, corev1.ContainerPort{
			Name: p.Name, ContainerPort: int32(p.Container), Protocol: protocol(p), //nolint:gosec // a validated port
		})
	}
	c.ReadinessProbe = probe(x.Readiness)
	c.Resources = s.resources(x.Resources, s.path+".kubernetes."+field)
	return c
}

func protocol(p spec.Port) corev1.Protocol {
	if p.Protocol == spec.UDP {
		return corev1.ProtocolUDP
	}
	return corev1.ProtocolTCP
}

// secretRefs wires each secret reference in as a variable or a file.
func (s *svcRender) secretRefs(c *corev1.Container) {
	refs := s.svc.Model.Secrets
	for _, name := range slices.Sorted(maps.Keys(refs)) {
		ref := refs[name]
		p := s.path + ".secrets." + name
		info, known := s.planned(ref.Ref)
		if !known {
			s.r.errorf(p, "secret %q is not in the secret plan", ref.Ref)
			continue
		}
		if !slices.Contains(s.secrets, ref.Ref) {
			s.secrets = append(s.secrets, ref.Ref)
		}
		key := ref.Key
		if key == "" && ref.File == "" {
			if len(info.Keys) != 1 {
				s.r.errorf(p, "secret %q holds %s: say which key", ref.Ref, strings.Join(info.Keys, ", "))
				continue
			}
			key = info.Keys[0]
		}
		if ref.File == "" {
			c.Env = append(c.Env, corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: ref.Ref}, Key: key},
			}})
			continue
		}
		vol := "secret-" + strings.ToLower(strings.ReplaceAll(name, "_", "-"))
		src := &corev1.SecretVolumeSource{SecretName: ref.Ref}
		if ref.Mode != nil {
			mode := int32(*ref.Mode) //nolint:gosec // validated as 0 to 0777
			src.DefaultMode = &mode
		}
		mount := corev1.VolumeMount{Name: vol, MountPath: ref.File, ReadOnly: true}
		if key != "" {
			src.Items = []corev1.KeyToPath{{Key: key, Path: path.Base(ref.File)}}
			mount.SubPath = path.Base(ref.File)
		}
		s.volumes = append(s.volumes, corev1.Volume{Name: vol, VolumeSource: corev1.VolumeSource{Secret: src}})
		s.mounts = append(s.mounts, mount)
	}
}

func (s *svcRender) planned(name string) (secret.Info, bool) {
	if s.r.in.Secrets == nil {
		return secret.Info{}, false
	}
	return s.r.in.Secrets.Get(name)
}

// Default requests, for a container that states neither a request nor a
// limit for the resource. A pod with no requests at all is the first evicted
// under node pressure and is scheduled as though it used nothing.
const (
	defaultCPURequest    = "10m"
	defaultMemoryRequest = "32Mi"
)

func (s *svcRender) resources(res *spec.Resources, at string) corev1.ResourceRequirements {
	out := s.statedResources(res, at)
	for name, def := range map[corev1.ResourceName]string{
		corev1.ResourceCPU: defaultCPURequest, corev1.ResourceMemory: defaultMemoryRequest,
	} {
		_, req := out.Requests[name]
		_, lim := out.Limits[name]
		if req || lim {
			continue
		}
		if out.Requests == nil {
			out.Requests = corev1.ResourceList{}
		}
		out.Requests[name] = resource.MustParse(def)
	}
	return out
}

func (s *svcRender) statedResources(res *spec.Resources, at string) corev1.ResourceRequirements {
	var out corev1.ResourceRequirements
	if res == nil {
		return out
	}
	set := func(list *corev1.ResourceList, name corev1.ResourceName, v, field string) {
		if v == "" {
			return
		}
		q, err := resource.ParseQuantity(v)
		if err != nil {
			s.r.errorf(at+".resources."+field, "%q is not a quantity", v)
			return
		}
		if *list == nil {
			*list = corev1.ResourceList{}
		}
		(*list)[name] = q
	}
	set(&out.Requests, corev1.ResourceCPU, res.CPURequest, "cpuRequest")
	set(&out.Requests, corev1.ResourceMemory, res.MemoryRequest, "memoryRequest")
	set(&out.Limits, corev1.ResourceCPU, res.CPULimit, "cpuLimit")
	set(&out.Limits, corev1.ResourceMemory, res.MemoryLimit, "memoryLimit")
	return out
}

func probe(rd *spec.Readiness) *corev1.Probe {
	if rd == nil {
		return nil
	}
	p := &corev1.Probe{
		PeriodSeconds:       seconds(rd.Interval),
		TimeoutSeconds:      seconds(rd.Timeout),
		FailureThreshold:    int32(rd.Retries), //nolint:gosec // validated small
		InitialDelaySeconds: seconds(rd.StartPeriod),
	}
	switch {
	case rd.HTTP != nil:
		p.HTTPGet = &corev1.HTTPGetAction{Path: rd.HTTP.Path, Port: portRef(rd.HTTP.Port)}
	case rd.TCP != nil:
		p.TCPSocket = &corev1.TCPSocketAction{Port: portRef(rd.TCP.Port)}
	default:
		p.Exec = &corev1.ExecAction{Command: slices.Clone(rd.Exec)}
	}
	return p
}

func seconds(d time.Duration) int32 {
	return int32(d / time.Second) //nolint:gosec // durations in a stack are small
}

func portRef(p string) intstr.IntOrString {
	if n, err := strconv.ParseInt(p, 10, 32); err == nil {
		return intstr.FromInt32(int32(n))
	}
	return intstr.FromString(p)
}

// storage turns the service's volumes into pod volumes and claims.
func (s *svcRender) storage() {
	size := resource.MustParse(defaultStorageSize)
	var class *string
	if st := s.svc.Settings.Storage; st != nil {
		size = st.Size
		if st.Class != "" {
			class = &st.Class
		}
	}
	for i, v := range s.svc.Model.Volumes {
		p := fmt.Sprintf("%s.volumes[%d]", s.path, i)
		var name string
		switch {
		case v.Type == spec.VolumeNamed && v.Source == "":
			// Anonymous: disk scratch that lives as long as the pod.
			name = "scratch-" + strconv.Itoa(i)
			s.volumes = append(s.volumes, corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			}})
		case v.Type == spec.VolumeNamed:
			claim := corev1.PersistentVolumeClaim{
				ObjectMeta: s.meta(v.Source),
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					StorageClassName: class,
					Resources:        corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: size}},
				},
			}
			name = v.Source
			if s.svc.Settings.Kind == stack.StatefulSet {
				claim.Namespace = ""
				s.claims = append(s.claims, claim)
			} else {
				claim.Name = s.svc.Name + "-" + v.Source
				claim.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "PersistentVolumeClaim"}
				s.pvcs = append(s.pvcs, &claim)
				s.volumes = append(s.volumes, corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim.Name},
				}})
			}
		case v.Type == spec.VolumeTemp:
			name = "tmp-" + strconv.Itoa(i)
			dir := &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory}
			if v.Size != "" {
				limit, err := resource.ParseQuantity(v.Size)
				if err != nil {
					s.r.errorf(p+".tmpfs.size", "%q is not a quantity", v.Size)
					continue
				}
				dir.SizeLimit = &limit
			}
			s.volumes = append(s.volumes, corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{EmptyDir: dir}})
		default:
			s.r.errorf(p, "a %s volume cannot be honored: a cluster has no path on the developer's machine", v.Type)
			continue
		}
		s.mounts = append(s.mounts, corev1.VolumeMount{Name: name, MountPath: v.Target, ReadOnly: v.ReadOnly})
	}
}

// files holds the service's files in one ConfigMap, mounted file by file.
func (s *svcRender) files() {
	if len(s.podFiles()) == 0 {
		return
	}
	cm := &corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: s.meta(filesConfigMap(s.svc.Name)),
		Data:       map[string]string{},
	}
	src := &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: cm.Name}}
	add := func(f stack.File) corev1.VolumeMount {
		key := stack.FileKey(f.Path)
		cm.Data[key] = f.Content
		src.Items = append(src.Items, corev1.KeyToPath{Key: key, Path: key, Mode: f.Mode})
		return corev1.VolumeMount{Name: stack.FilesVolume, MountPath: f.Path, SubPath: key, ReadOnly: true}
	}
	for _, f := range s.svc.Settings.Files {
		s.mounts = append(s.mounts, add(f))
	}
	s.own = map[string][]corev1.VolumeMount{}
	for _, x := range slices.Concat(s.svc.Init, s.svc.Sidecars) {
		for _, f := range x.Files {
			s.own[x.Name] = append(s.own[x.Name], add(f))
		}
	}
	s.pvcs = append(s.pvcs, cm)
	s.volumes = append(
		s.volumes,
		corev1.Volume{Name: stack.FilesVolume, VolumeSource: corev1.VolumeSource{ConfigMap: src}},
	)
}

// podFiles are every file written into the pod: the service's, then each
// init and sidecar container's own.
func (s *svcRender) podFiles() []stack.File {
	out := slices.Clone(s.svc.Settings.Files)
	for _, x := range slices.Concat(s.svc.Init, s.svc.Sidecars) {
		out = append(out, x.Files...)
	}
	return out
}

// filesConfigMap names the ConfigMap that holds a service's files.
func filesConfigMap(service string) string { return service + "-files" }

// podTemplate builds the pod, with the content hash that rolls it exactly
// when a secret it uses changes.
func (s *svcRender) podTemplate(c corev1.Container) corev1.PodTemplateSpec {
	id := s.r.id
	labels := maps.Clone(s.svc.Settings.PodLabels)
	if labels == nil {
		labels = map[string]string{}
	}
	maps.Copy(labels, s.labels)
	delete(labels, id.LevelLabel()) // a new level must not roll pods
	maps.Copy(labels, id.SelectorLabels(s.svc.Name))
	annotations := maps.Clone(s.svc.Settings.PodAnnotations)
	if annotations == nil {
		annotations = map[string]string{}
	}
	for k, v := range s.r.in.PodAnnotations[s.svc.Name] {
		if k == id.ContentHashAnnotation() {
			s.r.errorf(s.path, "pod annotation %q is written by k8s-rigging", k)
			continue
		}
		annotations[k] = v
	}
	annotations[id.ContentHashAnnotation()] = s.contentHash()
	off := false
	podSpec := corev1.PodSpec{
		Containers:         []corev1.Container{c},
		Volumes:            s.volumes,
		EnableServiceLinks: &off,
	}
	if g := s.svc.Settings.FSGroup; g != nil {
		fsGroup := *g
		podSpec.SecurityContext = &corev1.PodSecurityContext{FSGroup: &fsGroup}
	}
	if !s.svc.Settings.RelaxedSecurity {
		if podSpec.SecurityContext == nil {
			podSpec.SecurityContext = &corev1.PodSecurityContext{}
		}
		podSpec.SecurityContext.SeccompProfile = &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}
	}
	if !s.apiToken() {
		podSpec.AutomountServiceAccountToken = &off
	}
	if s.svc.Settings.Leases.Grants() {
		// The deprecated alias is set too: the API server fills
		// serviceAccountName from it, so owning only one of the two would
		// leave the other behind when the grant is removed.
		podSpec.ServiceAccountName = s.svc.Name
		podSpec.DeprecatedServiceAccount = s.svc.Name //nolint:staticcheck // owned so removing the grant clears it
	}
	for i, x := range s.svc.Init {
		podSpec.InitContainers = append(podSpec.InitContainers, s.extraContainer(x, c, fmt.Sprintf("init[%d]", i)))
	}
	for i, x := range s.svc.Sidecars {
		podSpec.Containers = append(podSpec.Containers, s.extraContainer(x, c, fmt.Sprintf("sidecars[%d]", i)))
	}
	if g := s.svc.NodeGroup; g != nil {
		podSpec.NodeSelector = maps.Clone(g.Labels)
		for _, t := range g.Taints {
			podSpec.Tolerations = append(podSpec.Tolerations, toleration(t))
		}
	}
	return corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels, Annotations: annotations}, Spec: podSpec}
}

// contentHash covers the secrets the pod uses and the files it is given:
// a file is mounted by subPath, which a running pod never sees change.
func (s *svcRender) contentHash() string {
	parts := make([][]byte, 0, 2*len(s.secrets))
	slices.Sort(s.secrets)
	for _, name := range s.secrets {
		info, _ := s.planned(name)
		parts = append(parts, []byte(name), []byte(info.Fingerprint))
	}
	for _, f := range s.podFiles() {
		mode := "default"
		if f.Mode != nil {
			mode = strconv.FormatInt(int64(*f.Mode), 8)
		}
		// "file:" cannot begin a secret name, so a file never hashes as one.
		parts = append(parts, []byte("file:"+f.Path), []byte(mode+"\n"+f.Content))
	}
	return identity.Hash(parts...)
}

// toleration reads "key=value:Effect" or "key:Effect".
func toleration(taint string) corev1.Toleration {
	kv, effect, _ := strings.Cut(taint, ":")
	key, value, hasValue := strings.Cut(kv, "=")
	t := corev1.Toleration{Key: key, Effect: corev1.TaintEffect(effect), Operator: corev1.TolerationOpExists}
	if hasValue {
		t.Operator, t.Value = corev1.TolerationOpEqual, value
	}
	return t
}

func (s *svcRender) replicas() *int32 {
	n := int32(1)
	if s.svc.Model.Replicas != nil {
		n = int32(*s.svc.Model.Replicas) //nolint:gosec // validated non-negative
	}
	return &n
}

func (s *svcRender) deployment(pod corev1.PodTemplateSpec) runtime.Object {
	d := &appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: s.objectMeta(),
		Spec: appsv1.DeploymentSpec{
			Replicas: s.replicas(),
			Selector: &metav1.LabelSelector{MatchLabels: s.r.id.SelectorLabels(s.svc.Name)},
			Template: pod,
		},
	}
	if st := s.svc.Settings.Strategy; st != "" {
		d.Spec.Strategy.Type = appsv1.DeploymentStrategyType(st)
	}
	return d
}

func (s *svcRender) statefulSet(pod corev1.PodTemplateSpec) runtime.Object {
	return &appsv1.StatefulSet{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "StatefulSet"},
		ObjectMeta: s.objectMeta(),
		Spec: appsv1.StatefulSetSpec{
			Replicas:             s.replicas(),
			Selector:             &metav1.LabelSelector{MatchLabels: s.r.id.SelectorLabels(s.svc.Name)},
			Template:             pod,
			ServiceName:          s.svc.Name,
			PodManagementPolicy:  appsv1.ParallelPodManagement,
			VolumeClaimTemplates: s.claims,
			// Nothing outlives teardown, and a scale-down frees its storage.
			PersistentVolumeClaimRetentionPolicy: &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
				WhenDeleted: appsv1.DeletePersistentVolumeClaimRetentionPolicyType,
				WhenScaled:  appsv1.DeletePersistentVolumeClaimRetentionPolicyType,
			},
		},
	}
}

func (s *svcRender) job(pod corev1.PodTemplateSpec) runtime.Object {
	pod.Spec.RestartPolicy = corev1.RestartPolicyNever
	j := &batchv1.Job{
		TypeMeta:   metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"},
		ObjectMeta: s.objectMeta(),
		Spec:       batchv1.JobSpec{Template: pod},
	}
	if js := s.svc.Settings.Job; js != nil {
		j.Spec.BackoffLimit = js.BackoffLimit
		if js.ActiveDeadline > 0 {
			d := int64(js.ActiveDeadline / time.Second)
			j.Spec.ActiveDeadlineSeconds = &d
		}
		if js.TTLAfterFinished > 0 {
			ttl := int32(js.TTLAfterFinished / time.Second) //nolint:gosec // a duration in a stack is small
			j.Spec.TTLSecondsAfterFinished = &ttl
		}
	}
	return j
}

// serviceObject is the Service in front of the pods: headless for a
// StatefulSet, so each replica keeps a stable name. Nil without ports.
func (s *svcRender) serviceObject() runtime.Object {
	ports := make([]spec.Port, 0, len(s.svc.Ports))
	for _, p := range s.svc.Ports {
		ports = append(ports, p.Port)
	}
	for _, sc := range s.svc.Sidecars {
		for _, p := range sc.Ports {
			// A sidecar in front of one of the service's ports adds nothing.
			if !slices.ContainsFunc(ports, func(q spec.Port) bool { return q.Container == p.Container }) {
				ports = append(ports, p)
			}
		}
	}
	if len(ports) == 0 {
		return nil
	}
	svc := &corev1.Service{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: s.objectMeta(),
		Spec:       corev1.ServiceSpec{Selector: s.r.id.SelectorLabels(s.svc.Name)},
	}
	set := s.svc.Settings
	if set.Kind == stack.StatefulSet || set.Headless {
		svc.Spec.ClusterIP = corev1.ClusterIPNone
	}
	if set.Kind == stack.StatefulSet || set.PublishNotReady {
		svc.Spec.PublishNotReadyAddresses = true
	}
	for _, p := range ports {
		svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{
			Name:       servicePortName(p),
			Port:       int32(p.Container),                   //nolint:gosec // a validated port
			TargetPort: intstr.FromInt32(int32(p.Container)), //nolint:gosec // a validated port
			Protocol:   protocol(p),
		})
	}
	return svc
}

func servicePortName(p spec.Port) string {
	if p.Name != "" {
		return p.Name
	}
	return strings.ToLower(string(protocol(p))) + "-" + strconv.Itoa(p.Container)
}

// ingress routes the service's exposed hosts, with TLS from the secret
// whose hosts cover each one.
func (s *svcRender) ingress() runtime.Object {
	if len(s.svc.Expose) == 0 {
		return nil
	}
	ing := &networkingv1.Ingress{
		TypeMeta:   metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "Ingress"},
		ObjectMeta: s.meta(s.svc.Name),
	}
	// No class names the cluster's default; an empty string would name a
	// class called "", which nothing serves.
	if class := s.r.spec.Capabilities.IngressClass; class != "" {
		ing.Spec.IngressClassName = &class
	}
	prefix := networkingv1.PathTypePrefix
	tls := map[string][]string{} // secret -> hosts
	for _, e := range s.svc.Expose {
		backend := networkingv1.IngressServiceBackend{Name: s.svc.Name}
		for _, p := range s.svc.Ports {
			if p.Port.Name == e.Port || strconv.Itoa(p.Port.Container) == e.Port {
				backend.Port = networkingv1.ServiceBackendPort{Name: servicePortName(p.Port)}
			}
		}
		route := networkingv1.HTTPIngressPath{
			Path:     e.Path,
			PathType: &prefix,
			Backend:  networkingv1.IngressBackend{Service: &backend},
		}
		i := slices.IndexFunc(ing.Spec.Rules, func(r networkingv1.IngressRule) bool { return r.Host == e.Host })
		if i < 0 {
			ing.Spec.Rules = append(
				ing.Spec.Rules,
				networkingv1.IngressRule{Host: e.Host, IngressRuleValue: networkingv1.IngressRuleValue{
					HTTP: &networkingv1.HTTPIngressRuleValue{},
				}},
			)
			i = len(ing.Spec.Rules) - 1
		}
		ing.Spec.Rules[i].HTTP.Paths = append(ing.Spec.Rules[i].HTTP.Paths, route)
		if name, ok := secret.CoveringTLS(s.r.spec, e.Host); ok && !slices.Contains(tls[name], e.Host) {
			tls[name] = append(tls[name], e.Host)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(tls)) {
		ing.Spec.TLS = append(ing.Spec.TLS, networkingv1.IngressTLS{Hosts: tls[name], SecretName: name})
	}
	return ing
}

// sidecarPort reports whether a sidecar declares p.
func (s *svcRender) sidecarPort(p spec.Port) bool {
	for _, sc := range s.svc.Sidecars {
		if slices.ContainsFunc(sc.Ports, func(q spec.Port) bool {
			return q.Container == p.Container && protocol(q) == protocol(p)
		}) {
			return true
		}
	}
	return false
}
